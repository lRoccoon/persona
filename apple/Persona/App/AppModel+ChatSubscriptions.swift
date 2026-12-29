import Foundation
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit
import UserNotifications

extension AppModel {
    /// Keep an unqualified external open provisional until a hub supplies its row (#9167).
    func openExternal(machineID: String, sessionID: String, group: String?, latestAnswer: Bool = false) {
        TodoStore.shared.openedFromOutside() // a notification (the system's or the in-app banner) or a link (#41256)
        let key = resolve(machineID: machineID, sessionID: sessionID, group: group)
        open(key, latestAnswer: latestAnswer)
        if group.flatMap(link) == nil, latest(key) == nil, openChat == key {
            provisionalChat = (key, latestAnswer, agentsNavigationRevision)
        }
    }

    func resolveProvisionalChat() {
        guard let pending = provisionalChat else { return }
        guard pending.revision == agentsNavigationRevision, selectedTab == .chats else {
            provisionalChat = nil
            return
        }
        let key = resolve(machineID: pending.key.machineID, sessionID: pending.key.sessionID, group: nil)
        guard latest(key) != nil else { return }
        if key == pending.key { provisionalChat = nil; return }
        // ChatsView consumes openChat when it pushes, before the view reports itself visible.
        guard openChat == pending.key || visibleSession == pending.key else { return }
        provisionalChat = nil
        if latestAnswerFor == pending.key { latestAnswerFor = nil }
        open(key, latestAnswer: pending.latestAnswer)
    }


    func open(_ key: SessionKey, latestAnswer: Bool = false, reveal: String? = nil, revealKey: SessionKey? = nil) {
        guard !isDeletedConversation(key) else { return }
        archivedLinkLookup?.cancel()
        archivedLinkLookup = nil
        provisionalChat = nil
        // Links to parked earlier `engine_history` legs route to the active session that owns them (#23393).
        if reveal == nil, revealKey == nil, !openingExactStar(key), latest(key)?.isArchivedAgent != true,
           let active = activeEngineHistoryHome(key), active != key {
            moveDraft(from: key, to: active)
            open(active, latestAnswer: latestAnswer)
            return
        }
        // A side session lives in its parent's chat (#7944): its parent opens with the side shown over it, not with a
        // child's card revealed (`openChat` turns it into the parent and `sideLanding`).
        if reveal == nil, revealKey == nil, !openingExactStar(key), sideFold.home[key] == nil,
           let home = localChildHome(key), home.key != key {
            moveDraft(from: key, to: home.key)
            open(home.key, latestAnswer: latestAnswer, reveal: home.childID, revealKey: home.childKey)
            return
        }
        // A prior missing answer must not flash on a reopen before the lookup returns (#8748).
        clearMissingSessionDetail(key)
        if let revealKey {
            revealToken += 1
            revealChild = ChildReveal(key: revealKey, token: revealToken)
        } else if let reveal {
            revealToken += 1
            revealChild = ChildReveal(sessionID: reveal, token: revealToken)
        } else {
            revealChild = nil
        }
        if latestAnswer { latestAnswerFor = key }
        if session(key)?.assistant == true {
            // A conversation of another group's Persona: that group's Persona. Also off the shell's Settings sheet and back
            // at the conversation from a page pushed on it, even when it is the one already open (#3818).
            openAssistantConversation(key)
        } else {
            shellSettings = false // the shell's Settings sheet would cover the chat (#3818)
            #if os(iOS)
            if let shell = tabRouter as? ShellState, shell.drawer.isOpen { shell.drawer.close() } // and so would the drawer
            #endif
            selectedTab = .chats
            openChat = key
            // A push / Inbox / link can open another manager's Agent while the filtered list never lands its row
            // (#8748): fetch that one row now, not only once the chat subscribes on a paged hub.
            if sessionIndex[key] == nil { Task { if openChat == key { await refreshSessionDetail(key) } } }
        }
    }

    /// An Agent opened from inside a page (a Brief card, Knowledge, a to-do, a meeting, a card in a conversation): a
    /// drill-down (#9971, #12006). `push` puts the chat on top of that page, with Back to it, and the sidebar's selection
    /// stays: the conversation's path (`pushInboxChat`), or a page's own destination (`pushedAgentChat`). A folded child
    /// opens as its parent with its card shown, as `open` does. With no `push`, for another hub's Agent, or for a Persona
    /// conversation, it opens as `open` does.
    func openInPage(_ key: SessionKey, push: ((SessionKey) -> Void)?) {
        guard let push, key.group == (hub?.group ?? ""), session(key)?.assistant != true, key != assistantMain else {
            open(key)
            return
        }
        provisionalChat = nil
        var target = key
        if let active = activeEngineHistoryHome(key), active != key {
            moveDraft(from: key, to: active)
            target = active
        }
        if sideFold.home[target] == nil, let home = localChildHome(target), home.key != target, let childKey = home.childKey {
            moveDraft(from: target, to: home.key)
            target = home.key
            revealToken += 1
            revealChild = ChildReveal(key: childKey, token: revealToken)
        } else {
            revealChild = nil
        }
        clearMissingSessionDetail(target)
        push(target)
        if sessionIndex[target] == nil { Task { await refreshSessionDetail(target) } }
    }

    /// Asks the already-open parent chat to expand the card for `childKey` without switching tabs or resetting `openChat`.
    func requestRevealChild(_ childKey: SessionKey) {
        revealToken += 1
        revealChild = ChildReveal(key: childKey, token: revealToken)
    }

    /// The child index read `parent`'s children: its child cards, per-child metadata cells (for full subagent detail
    /// without adding children to `allSessions`), and when the read holds side sessions the lists, which fold them
    /// behind its Side Sessions chip (#7944). Summary child rows preserve detail-only fields already fetched for an
    /// open child session (`preservingDetails`).
    func childRowsRead(_ parent: SessionKey) {
        let rows = childIndex.knownNow(parent)
        for child in rows {
            let merged: Session
            if let existing = sessionIndex[child.key] {
                if (existing.rev ?? -1) > (child.rev ?? -1) {
                    merged = (existing.listWaiting != nil && child.listWaiting == nil)
                        ? existing.preservingDetails(from: child)
                        : existing
                } else {
                    merged = child.preservingDetails(from: existing)
                }
            } else {
                merged = child
            }
            publishSessionDetail(merged, for: child.key)
        }
        refreshChildFold(parent)
        if sideFoldGroups.contains(parent.group), rows.contains(where: SideFold.isSideRow) { sessionsChanged() }
    }

    func publishSessionDetail(_ row: Session?, for key: SessionKey) {
        let presenceChanged = sessionRegistry.publishDetail(row, for: key)
        if presenceChanged, interactionStore.hasAnyInteractionsOrGroups {
            refreshInteractionCells()
        }
    }

    func releaseUnheldDetail(_ key: SessionKey) {
        guard !isSubscribed(key), openChat != key, visibleSession != key, currentStore != key else { return }
        endDetailSubscription(key)
        if sessionIndex[key]?.unlisted == true { publishSessionDetail(nil, for: key) }
    }

    func holdHistory(_ row: Session) {
        let key = row.key
        guard row.unlisted, !isDeletedConversation(key), sessionIndex[key]?.unlisted != false,
              pendingSessions[key.machineRef]?.contains(where: { $0.key == key }) != true else { return }
        retainedSessionKeys.remove(key)
        clearMissingSessionDetail(key)
        publishSessionDetail(row, for: key)
        #if os(iOS)
        phoneChats.fallBack(from: key, in: self)
        #endif
    }

    /// An archive row can be shown as soon as it is opened, outside the active list and its counts.
    func holdArchivedAgent(_ row: Session) {
        clearMissingSessionDetail(row.key)
        publishSessionDetail(row, for: row.key)
    }

    func restoreArchivedAgent(_ key: SessionKey) async {
        guard latest(key)?.unlisted != true else { return }
        guard let api = api(key.group) else { return }
        do {
            try await api.unarchiveAgent(key)
            Haptics.success()
            toast = Toast(String(localized: "archivedAgents.restored", defaultValue: "Restored"), style: .success)
            await refreshSessionDetail(key, force: true)
            await refresh()
        } catch {
            Haptics.error()
            toast = Toast(error.shown ?? error.localizedDescription, style: .error)
        }
    }

    /// Reads all folded / cross-machine / archived-parent children of `parent` for Session Overview, serialized through
    /// the per-parent `childHints` gate so concurrent reads never race or roll back `childIndex`'s checkpoint.
    func refreshOverviewChildren(_ parent: SessionKey) async {
        guard !Task.isCancelled,
              features(parent.group).contains(ChildSessions.feature),
              let api = api(parent.group),
              socket(parent.group)?.state == .connected else { return }
        await runChildRefresh(parent, api: api, hint: nil, force: true)
    }

    func refreshChildFolds() {
        sessionRegistry.refreshAllChildFolds { self.foldedChildren($0) }
    }

    /// The parent page for a child whose parent row is already loaded. Nil when this key is not a folded child, or
    /// the parent row is not in hand: opening does not wait on a lookup.
    func localChildHome(_ key: SessionKey) -> ChildSessions.Home? {
        guard let row = session(key) ?? childIndex.row(key), !row.isArchivedAgent, let parentKey = ChildSessions.parentKey(row),
              let parent = session(parentKey) else { return nil }
        let home = ChildSessions.home(requested: key, row: row, parent: parent)
        return home.childID == nil ? nil : home
    }

    func chat(_ key: SessionKey) -> ChatStore {
        chatTick += 1
        chatUse[key] = chatTick
        if let c = chats[key] { return c }
        AgentSync.stopDiskPull(key)
        let c = ChatStore(key: key, cacheFolder: stateFolder)
        #if DEBUG
        ChatTrace.shared.note(key, "store made items=\(c.items.count) covered=\(c.covered)")
        #endif
        c.onArrived = { [weak self] in self?.saveOutbox() }
        c.onEchoed = { [weak self] message in
            guard message.state == .failed else { self?.echoed[key, default: []].append(message); return }
            Task { await self?.askAboutFailed(key, message.id) }
        }
        c.hubKeepsReceipts = { [weak self] in self?.hubKeepsNoReceipts(key.group) == false }
        c.onArrivedMessages = { [weak self] messages in
            for message in messages { self?.agentSwitch.noteSendEchoed(key, id: message.id) }
            self?.recordOwnSends(messages)
        }
        c.onEchoClientMsgIDs = { [weak self] ids in
            self?.agentSwitch.noteTranscriptClientMessageIDs(key, ids: ids)
            self?.forgetEchoed(key, copies: ids)
        }
        c.onWithdrawn = { [weak self] ids in self?.messagesWithdrawn(key, ids: ids) }
        if let current = session(key), current.assistant == true {
            c.updateQueuePhotoMarks(queued: current.queued, own: current.ownQueuedCount)
        }
        chats[key] = c
        evictChats()
        return c
    }

    /// Forgets a chat held in memory (its group went away).
    func dropChat(_ key: SessionKey, keepingTimeline: Bool = false) {
        echoed[key] = nil
        chats[key]?.stopCaching()
        AgentSync.stopDiskPull(key)
        #if DEBUG && os(iOS)
        if let store = chats[key] { ProductionContinuityShadow.shared.close(store) }
        #endif
        #if DEBUG
        if chats[key] != nil { ChatTrace.shared.note(key, "store dropped: its group went away") }
        #endif
        chats[key] = nil
        chatUse[key] = nil
        if !keepingTimeline { resetTimelineIfUnused(key) }
        subscribers[key] = nil
        #if os(iOS)
        pendingSpeechBacklog.remove(key)
        #endif
        detailAt[key] = nil
        shown.removeAll { $0.key == key }
        if visibleSession == key { visibleSession = shown.last?.key }
    }

    /// Why the composer of `key` is disabled when there is no session row: the hub could not provide one. Nil while a
    /// lookup is still out, or when a row is in hand (then `Session.sourceSubtitle` covers a real `!canSend`).
    func missingSessionReason(_ key: SessionKey) -> String? {
        guard sessionIndex[key] == nil, missingSessionDetails.contains(key) else { return nil }
        return String(localized: "This conversation isn't available")
    }

    func refreshSessionDetail(_ key: SessionKey, listHint: String? = nil, force: Bool = false) async {
        forgetRetainedIfUnheld(key)
        // Paged hubs refresh complete metadata for every open chat. Complete hubs fetch when the opened row is missing
        // from the filtered index, or when it was only kept by `retainHeldSessionRows` (another manager's Agent, #8748):
        // list-mode hubs no longer push full snapshots, so those retained rows would otherwise stay stale.
        let paged = sessionLists.lists[key.group]?.paged == true
        let missing = sessionIndex[key] == nil
        let retained = retainedSessionKeys.contains(key)
        let archived = sessionIndex[key]?.isArchivedAgent == true
        guard force || paged || missing || retained || archived || sessionIndex[key]?.unlisted == true else { return }
        let read = detailReads[key] ?? DetailRead()
        detailReads[key] = read
        var hint = listHint
        while let api = api(key.group) {
            guard read.gate.start(hint) else { return }
            await loadSessionDetail(key, api: api, listHint: hint, read: read)
            guard detailReads[key] === read else { return }
            guard case .hint(let next) = read.gate.finish() else { break }
            hint = next
        }
        detailReads[key] = nil
    }

    func loadSessionDetail(_ key: SessionKey, api: APIClient, listHint: String?, read: DetailRead) async {
        let generation = read.listGeneration
        func current() -> Bool {
            !Task.isCancelled && detailReads[key] === read && generation == read.listGeneration
                && self.api(key.group)?.config.url == api.config.url && !isDeletedConversation(key)
        }
        #if canImport(PersonaAgentSwitch)
        let switchEpoch = agentSwitch.currentEpoch(for: key)
        #else
        let switchEpoch: UInt64 = 0
        #endif
        do {
            // Only a listed row can participate in delivery and switch reconciliation.
            // An open history page may still display metadata without entering the list.
            let answer = try await api.sessionListDetailAnswer(key, title: latest(key)?.title ?? "", includingArchived: true)
            guard current() else { return }
            detailAt[key] = answer.revision
            guard let full = answer.row else {
                if answer.hidden || answer.confirmedMissing, sessionIndex[key]?.unlisted == true {
                    publishSessionDetail(nil, for: key)
                } else if retainedSessionKeys.contains(key) {
                    dropRetainedSessionRow(key)
                }
                noteMissingSessionDetail(key)
                #if os(iOS)
                if answer.hidden || answer.confirmedMissing { phoneChats.fallBack(from: key, in: self) }
                #endif
                return
            }
            if full.unlisted {
                if retainedSessionKeys.contains(key) { dropRetainedSessionRow(key) }
                if isSubscribed(key) || openChat == key || visibleSession == key || currentStore == key { holdHistory(full) }
                return
            }
            guard keepingUndeletedConversations([full]).first != nil else { return }
            clearMissingSessionDetail(key)
            if full.isArchivedAgent {
                holdArchivedAgent(full)
                return
            }
            if let parentKey = ChildSessions.parentKey(full) {
                // A folded child does not join the root window while its parent row exists.
                childIndex.hold(full)
                childRowsRead(parentKey)
                if let parent = await parentRow(parentKey, api: api) {
                    guard current() else { return }
                    if session(parent.key) == nil {
                        applySessions([parent.machineRef: Self.replacing(parent, in: sessionsByMachine[parent.machineRef] ?? [])])
                    }
                    if openChat == key {
                        moveDraft(from: key, to: parent.key)
                        open(parent.key, reveal: full.sessionID, revealKey: full.key)
                    }
                    return
                }
            }
            guard current() else { return }
            // In its place: the same row again must leave the list equal, or every reader of the sessions redraws
            // for nothing (#4683). A child whose parent is gone is a row of its own.
            applySessions([key.machineRef: Self.replacing(full, in: sessionsByMachine[key.machineRef] ?? [])], observeAgentSwitch: false)
            detailAt[key] = answer.revision
            observeAgentSwitchDetail(full, for: key, expectedEpoch: switchEpoch)
            await refreshOpenChildren(key, hint: listHint)
        } catch {
            guard current() else { return }
            detailAt[key] = nil
            if let failure = error as? APIError {
                if failure.sessionFailure(for: key) == .deleted {
                    landDeletedConversation(key)
                    return
                }
                if failure.status == 404, failure.code == "session_hidden",
                   failure.sessionFailure(for: key) == .nonDetail, sessionIndex[key]?.unlisted == true {
                    publishSessionDetail(nil, for: key)
                }
            }
            if sessionIndex[key] == nil { noteMissingSessionDetail(key) }
            if isSubscribed(key), !error.isQuiet { chat(key).error = error.localizedDescription }
        }
    }

    /// A hint about other sessions: the held chat's exact row still holds, now at the hint's revision, and is not read
    /// again (#9479; the web's rule since #6685, docs/protocol/protocol.md "Exact runtime-session detail"). Only when the
    /// hint starts where the last exact answer stands, does not name the chat, and no read of it is out; any other hint
    /// reads as before. Folded children keep their own gate.
    func passesOver(_ key: SessionKey, revision: String, changes: SessionListChanges?) -> Bool {
        guard let changes, let at = detailAt[key], at == changes.since, !changes.names(key),
              detailReads[key]?.gate.isRunning != true else { return false }
        detailAt[key] = revision
        return true
    }

    /// The hub answered with no row for a key we had only kept across a filtered landing: drop it so the composer
    /// reason can show (#8748).
    func dropRetainedSessionRow(_ key: SessionKey) {
        retainedSessionKeys.remove(key)
        let list = (sessionsByMachine[key.machineRef] ?? []).filter { $0.sessionID != key.sessionID }
        applySessions([key.machineRef: list])
    }

    func forgetRetainedIfUnheld(_ key: SessionKey) {
        guard retainedSessionKeys.contains(key) else { return }
        if !heldSessionKeys(group: key.group).contains(key) { retainedSessionKeys.remove(key) }
    }

    func noteMissingSessionDetail(_ key: SessionKey) {
        guard isSubscribed(key) || openChat == key || visibleSession == key else { return }
        if !missingSessionDetails.contains(key) { missingSessionDetails.insert(key) }
    }

    func clearMissingSessionDetail(_ key: SessionKey) {
        missingSessionDetails.remove(key)
    }

    /// The parent row when it is already listed, or one exact lookup while the socket is connected. Not connected:
    /// no lookup, and the child stays where it was opened.
    func parentRow(_ key: SessionKey, api: APIClient) async -> Session? {
        if let known = session(key) { return known }
        guard socket(key.group)?.state == .connected else { return nil }
        return try? await api.sessionListDetail(key, title: "")
    }

    /// The open parent's folded children, on a `sessions_list` hint. Nothing is read on a timer, and nothing is read
    /// again while the checkpoint is this hint or no child is missing, working or waiting.
    func refreshOpenChildren(_ key: SessionKey, hint: String?) async {
        guard features(key.group).contains(ChildSessions.feature),
              sessionLists.lists[key.group]?.paged == true,
              subscribers[key] != nil,
              let api = api(key.group),
              socket(key.group)?.state == .connected,
              ChildSessions.needsRead(parent: session(key), known: everyFoldedChild(key)) else { return }
        if let hint, childIndex.checkpoint(key) == hint { return }
        await runChildRefresh(key, api: api, hint: hint, force: false)
    }

    /// Single per-parent serialized child-page runner shared by `refreshOpenChildren` and `refreshOverviewChildren`:
    /// runs in a model-owned `Task` (`childRefreshTasks[key]`) so cancelling a caller (such as closing
    /// `SessionOverviewSheet`) detaches only that caller's waiter and never cancels an in-flight or
    /// `sessions_list`-queued refresh.
    func runChildRefresh(_ key: SessionKey, api: APIClient, hint: String?, force: Bool) async {
        childRefreshAPIs[key] = api
        var gate = childHints[key] ?? FetchHint()
        guard gate.start(hint) else {
            childHints[key] = gate
            if force {
                childForceQueued.insert(key)
                await waitForChildRefresh(key)
            }
            return
        }
        childHints[key] = gate
        childRefreshTasks[key] = Task { [weak self] in
            await self?.drainChildRefresh(key, initialAPI: api)
        }
        await waitForChildRefresh(key)
    }

    func drainChildRefresh(_ key: SessionKey, initialAPI: APIClient) async {
        while true {
            let api = childRefreshAPIs[key] ?? initialAPI
            await childIndex.refresh(parent: key, api: api) { [weak self] rows in
                guard let self else { return rows }
                return self.seenOutbox.landRows(rows, at: Date())
            }
            childRowsRead(key)
            var gate = childHints[key] ?? FetchHint()
            let pending = gate.finish()
            let forced = childForceQueued.remove(key) != nil
            switch pending {
            case .none:
                childHints[key] = gate
                finishChildRefresh(for: key)
                return
            case .hint(let queued):
                let shouldContinue: Bool
                if forced {
                    shouldContinue = true
                } else if !ChildSessions.needsRead(parent: session(key), known: everyFoldedChild(key)) {
                    shouldContinue = false
                } else if let queued, childIndex.checkpoint(key) == queued {
                    shouldContinue = false
                } else {
                    shouldContinue = true
                }
                guard shouldContinue else {
                    childHints[key] = gate
                    finishChildRefresh(for: key)
                    return
                }
                _ = gate.start(queued)
                childHints[key] = gate
            }
        }
    }

    /// Reads a paged parent's folded side sessions while the Agents list names an unread side (#13524, web `HoldSides`):
    /// shares `childIndex` and `childHints` with `refreshOpenChildren`, no timer, no-op on complete-list hubs.
    func refreshUnreadSides(_ key: SessionKey) async {
        guard sideFoldGroups.contains(key.group),
              features(key.group).contains(ChildSessions.feature),
              sessionLists.isPaged(key.group),
              let api = api(key.group),
              socket(key.group)?.state == .connected else { return }
        let parent = sessionsByMachine[key.machineRef]?.first { $0.sessionID == key.sessionID } ?? session(key)
        guard (parent?.children?.sidesUnread ?? 0) > 0 else { return }
        if childIndex.isLoaded(key), childIndex.knownNow(key).contains(where: SideFold.isSideRow) { return }
        await runChildRefresh(key, api: api, hint: nil, force: false)
    }

    func finishChildRefresh(for key: SessionKey) {
        childRefreshTasks[key] = nil
        childRefreshAPIs[key] = nil
        resumeChildRefreshWaiters(for: key)
    }

    func waitForChildRefresh(_ key: SessionKey) async {
        let waiterID = UUID()
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if Task.isCancelled || childRefreshTasks[key] == nil {
                    continuation.resume()
                    return
                }
                childRefreshWaiters[key, default: [:]][waiterID] = continuation
            }
        } onCancel: {
            Task { @MainActor [weak self] in
                self?.cancelChildRefreshWaiter(waiterID, for: key)
            }
        }
    }

    func cancelChildRefreshWaiter(_ waiterID: UUID, for key: SessionKey) {
        guard var waiters = childRefreshWaiters[key],
              let continuation = waiters.removeValue(forKey: waiterID) else { return }
        if waiters.isEmpty {
            childRefreshWaiters[key] = nil
        } else {
            childRefreshWaiters[key] = waiters
        }
        continuation.resume()
    }

    func resumeChildRefreshWaiters(for key: SessionKey) {
        guard let waiters = childRefreshWaiters.removeValue(forKey: key) else { return }
        for continuation in waiters.values { continuation.resume() }
    }

    /// `row` where the list has its session (any other copy of it dropped), or at the end when it has none: an unchanged
    /// row leaves the list equal.
    nonisolated static func replacing(_ row: Session, in list: [Session]) -> [Session] {
        let key = row.key
        guard let first = list.firstIndex(where: { $0.key == key }) else { return list + [row] }
        var out = list
        out[first] = row
        if out[(first + 1)...].contains(where: { $0.key == key }) {
            out = out.enumerated().filter { $0.offset <= first || $0.element.key != key }.map(\.element)
        }
        return out
    }

    func subscribe(_ key: SessionKey, by owner: UUID) {
        guard !isDeletedConversation(key) else { return }
        let first = subscribers[key, default: []].isEmpty
        subscribers[key, default: []].insert(owner)
        guard first else { return }
        let store = chat(key)
        #if os(iOS)
        if UIDevice.current.userInterfaceIdiom == .phone { pendingSpeechBacklog.insert(key) }
        #endif
        forgetAgentLive(key) // a delta that crossed the last unsubscribe
        Task { if isSubscribed(key) { await refreshSessionDetail(key) } }
        socket(key.group)?.send(subscribeMessage(key))
        if (socket(key.group)?.state != .connected && (!store.loadedOnce || !store.anchored))
            || (!store.anchored && store.pageErrorKind != nil) {
            let generation = itemsLoadGenerations[key, default: 0]
            Task {
                // Unsubscribe invalidates this queued load before it can start a fresh retry cycle.
                guard itemsLoadGenerations[key, default: 0] == generation else { return }
                await loadInitial(key)
            }
        }
    }

    func unsubscribe(_ key: SessionKey, by owner: UUID) {
        guard var owners = subscribers[key], owners.remove(owner) != nil else { return }
        guard owners.isEmpty else { subscribers[key] = owners; return }
        subscribers[key] = nil
        cancelItemsAutoRetry(key, invalidateGeneration: true)
        chats[key]?.flushCache()
        #if os(iOS)
        pendingSpeechBacklog.remove(key)
        #endif
        endDetailSubscription(key)
        forgetAgentLive(key)
        sessionRegistry.clearLiveStatus(key)
        if openChat != key, visibleSession != key, !shown.contains(where: { $0.key == key }) {
            clearMissingSessionDetail(key)
            retainedSessionKeys.remove(key)
        }
        if let row = sessionIndex[key], row.isArchivedAgent || row.unlisted { publishSessionDetail(nil, for: key) }
        socket(key.group)?.send(["type": "unsubscribe", "machine_id": key.machineID, "session_id": key.sessionID])
    }

    /// An agent's live text holds only while its chat is subscribed: the hub sends `delta` to subscribers alone, so the
    /// `""` that ended it while nobody here was subscribed never comes, and on subscribing again the hub sends the live
    /// text only while a message is still being written (`sendLiveText`; the node checks it again on its new watch). Kept,
    /// the old words would be drawn again under a later message of the turn (only the latest message and a late copy
    /// of the one before are matched). So it goes when the subscription ends and again when one starts, as the web's
    /// chat starts each time it opens with none. The main chat's live text keeps its own rules.
    func forgetAgentLive(_ key: SessionKey) {
        guard let store = existingChat(key) else { return }
        updateLiveStatus(key, nil, working: false, subscribed: false)
        guard store.liveIsAgents else { return }
        deltas.drop(key)
        store.dropLive()
    }

    /// The socket of a group.
    func socket(_ group: String) -> LiveConnection? { link(group)?.live }

    func isSubscribed(_ key: SessionKey) -> Bool { subscribers[key] != nil }

    /// Check this view's live owner, not an environment value captured before an asynchronous completion.
    func isSubscribed(_ key: SessionKey, by owner: UUID) -> Bool { subscribers[key]?.contains(owner) == true }

    /// A chat view shows `key` (its completion pings are suppressed while it does).
    func show(_ key: SessionKey, by owner: UUID) {
        shown.removeAll { $0.owner == owner }
        shown.append((owner, key))
        visibleSession = key
        NotificationActions.clearDelivered(key) // what it said is on screen now (#3449)
        resolveProvisionalChat()
    }

    func hide(by owner: UUID) {
        let previous = visibleSession
        shown.removeAll { $0.owner == owner }
        visibleSession = shown.last?.key
        if let pending = provisionalChat, previous == pending.key, visibleSession != previous, openChat != pending.key {
            provisionalChat = nil
        }
    }

    /// Conversations currently on screen, open or subscribed; their U7 timeline state is never evicted by retention.
    func activeTimelineConversations() -> Set<String> {
        var conversations = Set<String>()
        if let key = visibleSession { conversations.insert(key.sessionID) }
        if let key = openChat { conversations.insert(key.sessionID) }
        for entry in shown { conversations.insert(entry.key.sessionID) }
        conversations.formUnion(subscribers.keys.map(\.sessionID))
        return conversations
    }

    /// Whether a retained, non-deleted chat key still shares the session id.
    func hasRetainedChatKey(sharing sessionID: String) -> Bool {
        chats.keys.contains { $0.sessionID == sessionID && !isDeletedConversation($0) }
    }

    /// Whether any conversation on a machine outside `groups` still shares the session id.
    func hasRetainedReference(to sessionID: String, outside groups: Set<String>) -> Bool {
        if chats.keys.contains(where: {
            $0.sessionID == sessionID && !groups.contains($0.group) && !isDeletedConversation($0)
        }) { return true }
        return sessionsByMachine.contains { key, rows in
            !groups.contains(key.group) && rows.contains { $0.sessionID == sessionID && $0.deleted != true }
        }
    }

    /// Drops the conversation's live U7 timeline state once no retained chat key shares its session id.
    func resetTimelineIfUnused(_ key: SessionKey) {
        guard !hasRetainedChatKey(sharing: key.sessionID) else { return }
        ChatTimelineU7Store.shared.reset(key.sessionID)
    }

    /// Asks for everything after the chat's stable committed cursor (`stableCovered`), or the last exchanges if
    /// nothing. Built only to be sent: the moves of the session's rev heard so far count as read
    /// (`AgentSync.subscribing`).
    func subscribeMessage(_ key: SessionKey) -> [String: Any] {
        AgentSync.shared.subscribing(key)
        var msg: [String: Any] = ["type": "subscribe", "machine_id": key.machineID, "session_id": key.sessionID, "lazy_images": true,
                                  "fold_work": true]
        let store = chat(key)
        let since = store.stableCovered
        if since > 0 { msg["since_seq"] = since }
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.recordSubscribeCursor(since > 0 ? since : nil, for: store)
        #endif
        return msg
    }
    /// The chat's store if one is in memory (never creates one: background sync writes to the disk cache instead).
    func existingChat(_ key: SessionKey) -> ChatStore? { chats[key] }

    func applyClearBoundary(_ span: ItemSpan, to store: ChatStore, at floor: Date? = nil) {
        let changed = store.adoptClearBoundary(span)
        let key = store.key
        if changed {
            deltas.drop(key)
            #if os(iOS)
            pendingSpeechBacklog.remove(key)
            #endif
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.close(store)
            #endif
        }
        guard key.group == hub?.group, changed || floor != nil else { return }
        let client = api(key.group)?.manager(feedManager(of: key.sessionID, group: key.group))
        TasksStore.shared.resetFeedAfterClear(
            key.sessionID, group: key.group, at: floor, clearFloorSeq: store.clearFloorSeq, api: client
        )
    }

    func applyDirectionClear(_ receipt: DirectionClearReceipt, to key: SessionKey) async {
        let span = ItemSpan(history: receipt.history, clearFloorSeq: receipt.clearFloorSeq)
        let store = chat(key)
        guard store.acceptsClearBoundary(span), store.acceptsClearReceipt(epoch: receipt.epoch) else { return }
        applyClearBoundary(span, to: store, at: receipt.clearFloorAt)
        await reload(key)
        await refreshSessionDetail(key, force: true)
    }

    /// Native continuity through its adapter. DEBUG instrumentation is isolated here; Release executes the same
    /// ChatStore methods directly and never carries the shadow's types or launch switches.
    func applyBatch(_ store: ChatStore, kind: NativeContinuityInput.Kind, items: [Item], span: ItemSpan,
                            backlog: Bool = false, hasMore: Bool? = nil, moreAfter: Bool = false,
                            fallback: Bool = false, batchMore: Bool = false) -> ChatStore.Gap {
        guard store.acceptsClearBoundary(span) else { return .none }
        #if DEBUG
        let before = (count: store.items.count, resets: store.resets, history: store.history)
        defer {
            if store.resets != before.resets || (before.count > 0 && store.items.isEmpty) {
                ChatTrace.shared.note(store.key, "store emptied by \(kind) batch: items \(before.count)→\(store.items.count) "
                                      + "resets \(before.resets)→\(store.resets) history \(store.history == before.history ? "same" : "changed")")
            }
        }
        #endif
        applyClearBoundary(span, to: store)
        #if DEBUG
        let gap = store.apply(.batch(kind, items: items, span: span, backlog: backlog,
                                     hasMore: hasMore, moreAfter: moreAfter, fallback: fallback,
                                     batchMore: batchMore)) ?? .none
        #else
        let gap = store.apply(items, span: span, backlog: backlog, hasMore: hasMore, moreAfter: moreAfter,
                              fallback: fallback, authoritativeTail: kind == .latest, batchMore: batchMore)
        #endif
        #if os(iOS)
        if kind == .after, !moreAfter, !batchMore, case .none = gap { pendingSpeechBacklog.remove(store.key) }
        #endif
        return gap
    }

    func replaceBatch(_ store: ChatStore, items: [Item], hasMore: Bool, span: ItemSpan, fallback: Bool = false) {
        applyClearBoundary(span, to: store)
        #if DEBUG
        // Rust's reload retains strictly newer pushes of the same history, matching ChatStore.replace.
        _ = store.apply(.batch(.reloaded, items: items, span: span, hasMore: hasMore, fallback: fallback))
        #else
        store.replace(with: items, hasMore: hasMore, span: span, fallback: fallback)
        #endif
    }

    func prependBatch(_ store: ChatStore, items: [Item], hasMore: Bool) {
        #if DEBUG
        _ = store.apply(.batch(.older, items: items, span: ItemSpan(), hasMore: hasMore))
        #else
        store.prepend(items, hasMore: hasMore)
        #endif
    }

    func unfoldBatch(_ store: ChatStore, fold: Item, items: [Item]) {
        #if DEBUG
        _ = store.apply(.range(items, fold: fold, more: false))
        #else
        store.unfold(fold, into: items)
        #endif
    }

    /// An independent HTTP response can finish a core fill or leave its next-page effect outstanding. The shadow
    /// checks that actual effect rather than inferring native scheduling across an await or through the fill gate.
    func applyPrefetch(_ store: ChatStore, items: [Item], span: ItemSpan, moreAfter: Bool, fallback: Bool = false) -> ChatStore.Gap {
        applyBatch(store, kind: .after, items: items, span: span, moreAfter: moreAfter, fallback: fallback)
    }


    func cancelAllItemsAutoRetries() {
        for entry in itemsAutoRetryTasks.values { entry.task.cancel() }
        itemsAutoRetryTasks.removeAll()
        itemsRetryAttempts.removeAll()
        for key in Array(itemsLoadGenerations.keys) {
            itemsLoadGenerations[key, default: 0] &+= 1
        }
        for chat in chats.values { chat.setAutoRetryPending(false) }
    }

    func cancelItemsAutoRetry(_ key: SessionKey, invalidateGeneration: Bool = true) {
        itemsAutoRetryTasks[key]?.task.cancel()
        itemsAutoRetryTasks[key] = nil
        itemsRetryAttempts[key] = nil
        if invalidateGeneration {
            itemsLoadGenerations[key, default: 0] &+= 1
        }
        existingChat(key)?.setAutoRetryPending(false)
    }

    func itemsRetryDelay(forAttempt attempt: Int) -> TimeInterval? {
        let delays = itemsRetryDelaysForTests ?? ItemsAutoRetryPolicy.delaysSeconds
        guard attempt >= 0, attempt < delays.count else { return nil }
        return delays[attempt]
    }

    func scheduleItemsAutoRetry(_ key: SessionKey, generation: Int, replacing activeTaskID: UUID? = nil) {
        guard itemsLoadGenerations[key] == generation else { return }
        let attempt = itemsRetryAttempts[key] ?? 0
        guard let delay = itemsRetryDelay(forAttempt: attempt) else {
            if itemsAutoRetryTasks[key]?.id != activeTaskID {
                itemsAutoRetryTasks[key]?.task.cancel()
            }
            itemsAutoRetryTasks[key] = nil
            existingChat(key)?.setAutoRetryPending(false)
            return
        }
        itemsRetryAttempts[key] = attempt + 1
        existingChat(key)?.setAutoRetryPending(true)
        if itemsAutoRetryTasks[key]?.id != activeTaskID {
            itemsAutoRetryTasks[key]?.task.cancel()
        }
        let taskID = UUID()
        let task = Task { [weak self] in
            defer {
                if let self, self.itemsAutoRetryTasks[key]?.id == taskID {
                    self.itemsAutoRetryTasks[key] = nil
                }
            }
            if delay > 0 {
                try? await Task.sleep(for: .seconds(delay))
            }
            guard !Task.isCancelled, let self else { return }
            guard self.itemsLoadGenerations[key] == generation else { return }
            let store = self.chat(key)
            guard !store.anchored || store.pageErrorKind != nil else {
                self.cancelItemsAutoRetry(key, invalidateGeneration: false)
                return
            }
            await self.loadInitial(key, isAutoRetry: true, expectedGeneration: generation, retryTaskID: taskID)
        }
        itemsAutoRetryTasks[key] = (id: taskID, task: task)
    }

    /// Explicit user retry from `ItemsLoadErrorBanner`: cancels pending auto-retries, prevents duplicate taps,
    /// and re-fetches `GET /items` (re-subscribing when connected).
    func retryLoadItems(_ key: SessionKey) {
        let store = chat(key)
        guard !store.retryingItems else { return }
        cancelItemsAutoRetry(key, invalidateGeneration: true)
        store.setRetryingItems(true)
        if isSubscribed(key), socket(key.group)?.state == .connected {
            socket(key.group)?.send(subscribeMessage(key))
        }
        Task { await loadInitial(key) }
    }

    func loadInitial(_ key: SessionKey, isAutoRetry: Bool = false, expectedGeneration: Int? = nil, retryTaskID: UUID? = nil) async {
        guard !isDeletedConversation(key) else { return }
        guard let api = api(key.group) else {
            existingChat(key)?.setRetryingItems(false)
            return
        }
        let generation: Int
        if isAutoRetry {
            guard let expectedGeneration, itemsLoadGenerations[key] == expectedGeneration else { return }
            generation = expectedGeneration
        } else {
            itemsAutoRetryTasks[key]?.task.cancel()
            itemsAutoRetryTasks[key] = nil
            itemsRetryAttempts[key] = 0
            itemsLoadGenerations[key, default: 0] &+= 1
            generation = itemsLoadGenerations[key, default: 0]
        }
        do {
            let cached = chat(key)
            let afterSeq = cached.stableCovered
            let needsFreshTimelineMeta = timelineFoldPolicy(for: key) != nil && cached.timelineEntries.isEmpty
            if !cached.items.isEmpty, afterSeq > 0, !cached.hasFallbackItems, !cached.partial, !needsFreshTimelineMeta {
                // A restored continuous window opens at once; sync only what arrived after its stable covered cursor.
                #if DEBUG && os(iOS)
                ProductionContinuityShadow.shared.recordAfterCursor(afterSeq, for: cached)
                #endif
                let response = try await api.items(key, afterSeq: afterSeq)
                guard !Task.isCancelled, itemsLoadGenerations[key] == generation else { return }
                if response.moreAfter != true {
                    guard cached.acceptsClearBoundary(response.span) else { return }
                    let isFallback = response.fallback == true
                    let gap = applyBatch(cached, kind: .pushed, items: response.items, span: response.span,
                                         backlog: true, moreAfter: false, fallback: isFallback)
                    cached.applyTailBranches(response.tailBranches, authoritative: false)
                    cached.setRetryingItems(false)
                    if !isFallback {
                        if itemsAutoRetryTasks[key]?.id == retryTaskID { itemsAutoRetryTasks[key] = nil }
                        cancelItemsAutoRetry(key, invalidateGeneration: false)
                    } else if cached.pageErrorKind != nil {
                        scheduleItemsAutoRetry(key, generation: generation, replacing: retryTaskID)
                    } else {
                        cached.setAutoRetryPending(false)
                        if let entry = itemsAutoRetryTasks[key], entry.id != retryTaskID {
                            entry.task.cancel()
                            itemsAutoRetryTasks[key] = nil
                        }
                    }
                    settle(key, gap)
                    return
                }
            }
            let foldQuery = historyFoldQuery(for: key)
            let res = try await api.items(key, beforeSeq: nil, foldBackground: foldQuery.foldBackground,
                                          timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses)
            guard !Task.isCancelled, itemsLoadGenerations[key] == generation else { return }
            let store = chat(key)
            guard store.acceptsClearBoundary(res.span) else { return }
            let isFallback = res.fallback == true
            let gap: ChatStore.Gap
            if needsFreshTimelineMeta && !store.items.isEmpty {
                // Keep the restored snapshot visible while fetching, then replace wholesale so old and new fold groupings never mix.
                replaceBatch(store, items: res.items, hasMore: res.hasMore, span: res.span, fallback: isFallback)
                store.recordTimelineEntries(res.timelineEntries, replace: true)
                gap = .none
            } else {
                gap = applyBatch(store, kind: .latest, items: res.items, span: res.span, backlog: true, hasMore: res.hasMore, fallback: isFallback)
                store.recordTimelineEntries(res.timelineEntries)
            }
            store.applyBranchOverlay(items: res.items, tailBranches: res.tailBranches)
            store.setRetryingItems(false)
            if !isFallback {
                if itemsAutoRetryTasks[key]?.id == retryTaskID {
                    itemsAutoRetryTasks[key] = nil
                }
                cancelItemsAutoRetry(key, invalidateGeneration: false)
            } else if store.pageErrorKind != nil {
                scheduleItemsAutoRetry(key, generation: generation, replacing: retryTaskID)
            } else {
                store.setAutoRetryPending(false)
                if itemsLoadGenerations[key] == generation {
                    if itemsAutoRetryTasks[key]?.id != retryTaskID {
                        itemsAutoRetryTasks[key]?.task.cancel()
                    }
                    itemsAutoRetryTasks[key] = nil
                }
            }
            settle(key, gap)
        } catch {
            #if DEBUG
            ChatTrace.shared.note(key, "items failed: \(ChatTrace.failure(error))" + (isAutoRetry ? " (auto retry)" : ""))
            #endif
            guard !Task.isCancelled, itemsLoadGenerations[key] == generation else { return }
            if (error as? APIError)?.sessionFailure(for: key) == .deleted {
                landDeletedConversation(key)
                return
            }
            let store = chat(key)
            store.setRetryingItems(false)
            guard let failure = ItemsLoadErrorClassifier.classify(error) else { return }
            store.recordItemsLoadError(failure, historyNotFound: error.isHistoryNotFound)
            if !error.isHistoryNotFound && failure.retryable && (store.items.isEmpty || !store.anchored) {
                scheduleItemsAutoRetry(key, generation: generation, replacing: retryTaskID)
            } else {
                store.setAutoRetryPending(false)
                if itemsLoadGenerations[key] == generation {
                    if itemsAutoRetryTasks[key]?.id != retryTaskID {
                        itemsAutoRetryTasks[key]?.task.cancel()
                    }
                    itemsAutoRetryTasks[key] = nil
                }
            }
        }
    }

    /// Applies an authoritative branch rewind to the conversation's live U7 feed timeline and reloads the pruned feed
    /// snapshot from the hub. `to_turn` is the inclusive transcript effective causal sequence boundary of the
    /// retained tail; it is never compared with a card's independent feed causal_seq.
    func applyU7BranchRewind(_ key: SessionKey, items: [Item], cutAt itemID: String) async {
        guard hub == nil || key.group == hub?.group else { return }
        let store = chat(key)
        let api = api(key.group)?.manager(feedManager(of: key.sessionID, group: key.group))
        let snapshot = items.contains(where: { $0.id == itemID }) ? items : store.items
        if let target = snapshot.first(where: { $0.id == itemID })
            ?? store.items.first(where: { $0.id == itemID }) {
            let source = snapshot.first(where: { $0.id == itemID }) != nil ? snapshot : store.items
            let order = (target.seq, target.part)
            let survivors = source.filter { ($0.seq, $0.part) < order }
            let evidence = U7.rewindEvidence(
                previous: source.u7Items(), current: survivors.u7Items()
            )
            TasksStore.shared.resetFeedAfterRewind(
                key.sessionID, group: key.group, items: survivors, toTurn: evidence.toTurn,
                hasMore: store.hasMore, api: api, evidence: evidence
            )
            return
        }
        let timelinePrevious = ChatTimelineU7Store.shared.lastTranscriptItems(key.sessionID)
        let previousItems: [U7.Item]
        if timelinePrevious.contains(where: { $0.id == itemID }) {
            previousItems = timelinePrevious
        } else if !items.isEmpty {
            previousItems = items.u7Items()
        } else {
            previousItems = timelinePrevious
        }
        let page = await applyAuthoritativeLatestPage(key)
        let currentItems = page?.items ?? store.items
        let evidence = U7.rewindEvidence(
            previous: previousItems.isEmpty ? snapshot.u7Items() : previousItems,
            current: currentItems.u7Items()
        )
        TasksStore.shared.resetFeedAfterRewind(
            key.sessionID, group: key.group, items: currentItems, toTurn: evidence.toTurn,
            hasMore: page?.hasMore ?? store.hasMore, api: api, evidence: evidence
        )
    }

    /// Applies the authoritative latest `GET /items` page to the chat store and its branch overlay.
    @discardableResult
    func applyAuthoritativeLatestPage(_ key: SessionKey) async -> APIClient.ItemsResponse? {
        guard let api = api(key.group) else { return nil }
        let store = chat(key)
        do {
            let foldQuery = historyFoldQuery(for: key)
            let page = try await api.items(key, beforeSeq: nil, foldBackground: foldQuery.foldBackground,
                                           timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses)
            // The conversation may have been deleted, dropped or replaced while the page was in flight.
            guard !isDeletedConversation(key), existingChat(key) === store else { return nil }
            guard store.acceptsClearBoundary(page.span) else { return nil }
            let gap = applyBatch(store, kind: .latest, items: page.items, span: page.span, backlog: true, hasMore: page.hasMore, fallback: page.fallback == true)
            store.recordTimelineEntries(page.timelineEntries)
            store.applyBranchOverlay(items: page.items, tailBranches: page.tailBranches)
            settle(key, gap)
            return page
        } catch {
            return nil
        }
    }

    /// Silently refreshes authoritative `branch_group` and `tail_branches` from `GET /items` without resetting or flashing (#18238).
    func refreshBranchOverlay(_ key: SessionKey) async {
        _ = await applyAuthoritativeLatestPage(key)
    }

    /// Follows up on what a batch left to do (`ChatStore.Gap`).
    func settle(_ key: SessionKey, _ gap: ChatStore.Gap) {
        switch gap {
        case .none: break
        case .reload: Task { await reload(key) }
        case .fill:
            // Fetch at once. A live push can overtake the backlog asked for at subscribe time, so apply returns
            // .fill while that backlog is still on its way, but nothing needs the wait: fill re-reads `covered`
            // before every page, the `filling` set collapses concurrent fills for the key, and apply merges by
            // id and seq (a replaced transcript starts over with .reload). The backlog then only overlaps the
            // page already in flight; the delay sat on every real gap too (#4267).
            Task { await fill(key) }
        }
    }

    /// Fetches what comes after the chat's stable committed cursor (`stableCovered`), page by page, until it is whole;
    /// past 8 pages it starts over from the latest page instead.
    func fill(_ key: SessionKey, startingAfter: Int? = nil, shouldApply: (@MainActor () -> Bool)? = nil) async {
        _ = await fillCheckingFallback(key, startingAfter: startingAfter, shouldApply: shouldApply)
    }

    /// Same as `fill`, returning `true` if any fetched page or follow-up reload was served as a degraded `fallback`.
    func fillCheckingFallback(_ key: SessionKey, startingAfter: Int? = nil, shouldApply: (@MainActor () -> Bool)? = nil) async -> Bool {
        guard shouldApply?() ?? true, let api = api(key.group), !filling.contains(key) else { return false }
        filling.insert(key)
        let store = chat(key)
        var completed = false
        var sawFallback = false
        defer {
            filling.remove(key)
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.fillCompleted(completed, in: store)
            #endif
        }
        var nextAfter = startingAfter ?? store.stableCovered
        for _ in 0..<8 {
            guard shouldApply?() ?? true else { return sawFallback }
            let afterSeq = nextAfter
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.recordAfterCursor(afterSeq, for: store)
            #endif
            let response: APIClient.NewerResponse?
            do {
                response = try await api.items(key, afterSeq: afterSeq)
            } catch {
                #if DEBUG
                ChatTrace.shared.note(key, "fill failed after seq=\(afterSeq): \(ChatTrace.failure(error))")
                #endif
                response = nil
            }
            guard shouldApply?() ?? true else { return sawFallback }
            guard let r = response, store.acceptsClearBoundary(r.span) else { return sawFallback }
            let coveredBefore = store.covered
            let moreAfter = r.moreAfter == true
            let isFallback = r.fallback == true
            if isFallback { sawFallback = true }
            let contiguousMore = moreAfter && r.span.from.map { $0 <= coveredBefore } == true
            let gap = applyBatch(store, kind: .after, items: r.items, span: r.span, moreAfter: moreAfter, fallback: isFallback)
            store.applyTailBranches(r.tailBranches, authoritative: false)
            switch gap {
            case .none: completed = true; return sawFallback
            case .fill:
                let progressed = store.covered > coveredBefore
                    || r.span.to.map { $0 > coveredBefore || $0 > afterSeq } == true
                guard progressed else { completed = true; return sawFallback }
                if contiguousMore {
                    if let to = r.span.to {
                        if store.committedToSeq != nil {
                            nextAfter = to > afterSeq ? to : store.stableCovered
                        } else {
                            nextAfter = max(to, store.stableCovered)
                        }
                    } else {
                        nextAfter = store.stableCovered
                    }
                } else {
                    nextAfter = store.stableCovered
                }
                continue
            case .reload:
                if await reloadCheckingFallback(key, shouldApply: shouldApply) { sawFallback = true }
                completed = true
                return sawFallback
            }
        }
        if await reloadCheckingFallback(key, shouldApply: shouldApply) { sawFallback = true }
        completed = true
        return sawFallback
    }

    /// Starts the chat over from the latest page (the hole was too big, or the transcript was replaced).
    func reload(_ key: SessionKey, shouldApply: (@MainActor () -> Bool)? = nil) async {
        _ = await reloadCheckingFallback(key, shouldApply: shouldApply)
    }

    /// Same as `reload`, returning `true` when the hub answered with a degraded `fallback` page.
    func reloadCheckingFallback(_ key: SessionKey, shouldApply: (@MainActor () -> Bool)? = nil) async -> Bool {
        guard shouldApply?() ?? true, let api = api(key.group) else {
            if shouldApply?() ?? true { chat(key).clearPendingReload() }
            return false
        }
        var applied = false
        #if DEBUG && os(iOS)
        var completed = false
        let store = chat(key)
        #endif
        defer {
            if !applied { chat(key).clearPendingReload() }
            #if DEBUG && os(iOS)
            if !completed { ProductionContinuityShadow.shared.failed(.fillFailed, in: store) }
            #endif
        }
        do {
            let foldQuery = historyFoldQuery(for: key)
            let page = try await api.items(key, beforeSeq: nil, foldBackground: foldQuery.foldBackground,
                                           timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses)
            guard shouldApply?() ?? true else { return false }
            let targetStore = chat(key)
            guard targetStore.acceptsClearBoundary(page.span) else { return false }
            let isFallback = page.fallback == true
            replaceBatch(targetStore, items: page.items, hasMore: page.hasMore, span: page.span, fallback: isFallback)
            targetStore.recordTimelineEntries(page.timelineEntries, replace: true)
            applied = true
            targetStore.applyBranchOverlay(items: page.items, tailBranches: page.tailBranches)
            if !isFallback {
                cancelItemsAutoRetry(key, invalidateGeneration: false)
            }
            #if os(iOS)
            pendingSpeechBacklog.remove(key)
            #endif
            #if DEBUG && os(iOS)
            completed = true
            #endif
            ChatTrace.shared.note(key, "reload n=\(page.items.count) to=\(page.span.to.map(String.init) ?? "?") kept=\(chat(key).items.count - page.items.count)")
            return isFallback
        } catch {
            #if DEBUG
            ChatTrace.shared.note(key, "reload failed: \(ChatTrace.failure(error))")
            #endif
            // The defer reports one failed completion for both transport errors and fence cancellation.
            if shouldApply?() ?? true {
                let store = chat(key)
                if error.isHistoryNotFound {
                    store.error = error.shown
                    store.historyNotFound = true
                } else if (store.items.isEmpty || !store.anchored), let failure = ItemsLoadErrorClassifier.classify(error) {
                    store.recordItemsLoadError(failure, historyNotFound: false)
                    if failure.retryable && isSubscribed(key) {
                        itemsLoadGenerations[key, default: 0] &+= 1
                        let generation = itemsLoadGenerations[key, default: 0]
                        itemsRetryAttempts[key] = 0
                        scheduleItemsAutoRetry(key, generation: generation)
                    }
                }
            }
            return false
        }
    }

    /// Fetches the work a fold stands for into the chat, once at a time per fold (several rows of one open work line
    /// may ask together).
    func unfold(_ key: SessionKey, _ fold: Item) async throws {
        guard let api = api(key.group) else { return }
        let id = "\(key.path)/\(fold.id)/\(fold.foldRequestID)"
        if let running = unfolding[id] {
            _ = try await running.value
            return
        }
        let store = chat(key)
        let history = store.history
        let includeEarlier = store.showingEarlierHistory && fold.foldStartSeq <= (store.clearFloorSeq ?? 0)
        let task = Task { try await api.foldedWork(key, fold, includeBeforeClear: includeEarlier) }
        // The transport helper returns the concatenated pages. One range event applies the same complete work to
        // both implementations, so a final empty page cannot erase the previous page in the mirror.
        #if DEBUG
        _ = chat(key).apply(.event(.openFold, fold: fold))
        #endif
        unfolding[id] = task
        defer { unfolding[id] = nil }
        do {
            let items = try await task.value
            guard store.history == history, !includeEarlier || store.showingEarlierHistory else { return }
            unfoldBatch(store, fold: fold, items: items)
        } catch {
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.failed(.rangeFailed, in: chat(key), fold: fold)
            #endif
            throw error
        }
    }

    /// Lazily fetches one range page of a server-side background fold (`scope == "background"`) into the session-memory
    /// cache keyed by `fold.id`, continuing from `continueFrom` (`more == true`). Never writes to the persistent cache.
    @discardableResult
    func expandBackgroundFold(_ key: SessionKey, _ fold: Item, continueFrom: Int? = nil) async -> ExpandedBackgroundFold? {
        guard fold.fold?.isBackground == true, let api = api(key.group) else { return nil }
        let store = chat(key)
        if continueFrom == nil, let cached = store.loadedBackgroundFold(fold.id) { return cached }
        let taskID = "\(key.path)/\(fold.id)/\(continueFrom ?? fold.seq)"
        if let running = backgroundFoldTasks[taskID] {
            _ = try? await running.value
            return store.loadedBackgroundFold(fold.id)
        }
        let history = store.history
        let includeEarlier = store.showingEarlierHistory && fold.seq <= (store.clearFloorSeq ?? 0)
        let task = Task { try await api.backgroundFoldPage(key, fold: fold, continueFrom: continueFrom, includeBeforeClear: includeEarlier) }
        backgroundFoldTasks[taskID] = task
        if continueFrom == nil { store.setBackgroundFoldLoading(fold.id) }
        defer { backgroundFoldTasks[taskID] = nil }
        do {
            let page = try await task.value
            guard store.history == history, !includeEarlier || store.showingEarlierHistory else { return nil }
            store.applyBackgroundFoldPage(fold.id, page: page, continuation: continueFrom != nil)
            return store.loadedBackgroundFold(fold.id)
        } catch {
            if store.history == history { store.setBackgroundFoldFailed(fold.id, message: error.shown ?? error.localizedDescription) }
            return nil
        }
    }

    /// Expands an inner work fold (`scope != "background"`) inside an already-expanded server background fold using
    /// its raw range (`from_seq..through_seq`, no `fold_background=1`), staying in session memory.
    @discardableResult
    func expandBackgroundInnerFold(_ key: SessionKey, parentID: String, fold: Item) async -> Bool {
        guard fold.fold?.isBackground != true, let api = api(key.group) else { return false }
        let store = chat(key)
        guard store.loadedBackgroundFold(parentID) != nil else { return false }
        let history = store.history
        let includeEarlier = store.showingEarlierHistory && fold.foldStartSeq <= (store.clearFloorSeq ?? 0)
        do {
            let items = try await api.foldedWork(key, fold, includeBeforeClear: includeEarlier)
            guard store.history == history, !includeEarlier || store.showingEarlierHistory else { return false }
            return store.expandBackgroundFoldInner(parentID, fold: fold, items: items)
        } catch {
            return false
        }
    }

    /// The page before the oldest item; `turns` whole exchanges (the saved reading place's search asks for more).
    /// False when no page came (nothing older, already loading, or an error).
    @discardableResult
    func loadOlder(_ key: SessionKey, turns: Int = 2) async -> Bool {
        SDKOperations.olderLoaded()
        let store = chat(key)
        if !store.hasMore, store.showingEarlierHistory {
            return await loadEarlierDirectionHistory(key, turns: turns)
        }
        guard let api = api(key.group), store.hasMore, !store.isLoadingOlder,
              let first = store.items.first(where: { $0.seq > (store.clearFloorSeq ?? -1) }) else { return false }
        let requestedHistory = store.history
        store.isLoadingOlder = true
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.loadOlder(store)
        #endif
        defer { store.isLoadingOlder = false }
        do {
            let foldQuery = historyFoldQuery(for: key)
            let res = try await api.items(key, beforeSeq: first.seq, turns: turns,
                                          foldBackground: foldQuery.foldBackground,
                                          timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses)
            guard !Task.isCancelled, store.history == requestedHistory, store.acceptsClearBoundary(res.span) else { return false }
            if store.adoptableClearChange(res.span) {
                applyClearBoundary(res.span, to: store)
                await reload(key)
                return false
            }
            guard requestedHistory == nil || res.history == nil || requestedHistory == res.history else { return false }
            prependBatch(store, items: res.items, hasMore: res.hasMore)
            store.recordTimelineEntries(res.timelineEntries)
            return true
        } catch {
            let missing = error.isHistoryNotFound
            #if DEBUG && os(iOS)
            if !missing { ProductionContinuityShadow.shared.failed(.olderFailed, in: store) }
            #endif
            if missing, store.history == requestedHistory { prependBatch(store, items: [], hasMore: false) }
            if !error.isOffline { show(error) } // scrolling up while offline: the title says why nothing comes
            return false
        }
    }

    @discardableResult
    func loadEarlierDirectionHistory(_ key: SessionKey, turns: Int = 2) async -> Bool {
        let store = chat(key)
        guard !Task.isCancelled, !store.isLoadingOlder, let floor = store.clearFloorSeq,
              floor >= 0, floor < Int.max else { return false }
        if floor == 0 {
            guard !store.showingEarlierHistory else { return false }
            store.revealEarlierHistoryWithoutItems()
            return true
        }
        guard let api = api(key.group), let history = store.history,
              let before = store.showingEarlierHistory ? store.earlierBefore : floor + 1 else { return false }
        store.isLoadingOlder = true
        defer { store.isLoadingOlder = false }
        do {
            let foldQuery = historyFoldQuery(for: key)
            let page = try await api.items(key, beforeSeq: before, turns: turns, includeBeforeClear: true,
                                           foldBackground: foldQuery.foldBackground,
                                           timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses)
            guard !Task.isCancelled, store.history == history else { return false }
            if store.adoptableClearChange(page.span) {
                applyClearBoundary(page.span, to: store)
                await reload(key)
                return false
            }
            guard page.history == history, page.clearFloorSeq == floor else { return false }
            store.appendEarlierHistory(page, requestedBefore: before)
            store.recordTimelineEntries(page.timelineEntries)
            return true
        } catch {
            if !Task.isCancelled { show(error) }
            return false
        }
    }
}
