import Foundation
import PersonaWire
#if canImport(PersonaAgentSwitch)
import PersonaAgentSwitch
#endif

extension AppModel {
    /// Resolves a parked `engine_history` leg to the active session that owns it on the same Hub and computer.
    func activeEngineHistoryHome(_ key: SessionKey) -> SessionKey? {
        #if canImport(PersonaAgentSwitch)
        let listed = sessionsByMachine[key.machineRef] ?? []
        return AgentSwitchAdapter.activeSession(for: key, listed: listed)
        #else
        return nil
        #endif
    }

    /// Observes a freshly fetched complete session row into the engine-switch coordinator unless superseded by a write.
    func observeAgentSwitchDetail(_ row: Session, for key: SessionKey, expectedEpoch: UInt64) {
        #if canImport(PersonaAgentSwitch)
        agentSwitch.observeDetailRow(
            row,
            for: key,
            expectedEpoch: expectedEpoch,
            hubFeatures: features(key.group),
            onFollow: handleAgentSwitchFollow
        )
        #endif
    }

    #if canImport(PersonaAgentSwitch)
    func pickAgentSwitch(
        _ key: SessionKey,
        session: Session,
        launcher: SwitchLauncher,
        model pickedModel: String?,
        effort: String?
    ) async -> AgentSwitchStore.PickOutcome {
        guard !session.unlisted, latest(key)?.unlisted != true else {
            return .refused(String(localized: "This session is view-only"))
        }
        guard let api = api(key.group) else {
            return .refused(String(localized: "Can't reach the hub"))
        }
        let outcome = await agentSwitch.pick(
            key: key,
            session: session,
            hubFeatures: features(key.group),
            launcher: launcher,
            model: pickedModel,
            effort: effort,
            api: api
        ) { [weak self] targetKey, epoch in
            await self?.refreshSwitchSessionRow(targetKey, expectedEpoch: epoch)
        }
        switch outcome {
        case .acknowledged(let changed):
            Haptics.success()
            if changed, let viewState = agentSwitch.viewState(for: key), case .scheduled(let scheduled) = viewState.phase {
                let target = AgentSwitchAdapter.targetSummary(scheduled.target)
                toast = Toast(String(localized: "Switch scheduled: your next message switches to \(target)."))
            }
            flushOutbox()
        case .refused(let reason), .rejected(let reason):
            Haptics.error()
            toast = Toast(reason, style: .error)
        case .uncertain:
            toast = Toast(String(localized: "Checking switch status with the hub…"), style: .info)
        }
        return outcome
    }

    @discardableResult
    func cancelAgentSwitch(_ key: SessionKey) async -> Bool {
        guard let api = api(key.group) else {
            toast = Toast(String(localized: "Can't reach the hub"), style: .error)
            return false
        }
        let ok = await agentSwitch.cancel(
            key: key,
            session: latest(key),
            hubFeatures: features(key.group),
            api: api
        ) { [weak self] targetKey, epoch in
            await self?.refreshSwitchSessionRow(targetKey, expectedEpoch: epoch)
        }
        if ok {
            Haptics.success()
            flushOutbox()
        } else {
            Haptics.error()
        }
        return ok
    }

    func refreshSwitchSessionRow(_ key: SessionKey, expectedEpoch: UInt64) async {
        guard let api = api(key.group) else { return }
        do {
            let answer = try await api.sessionListDetailAnswer(key, title: latest(key)?.title ?? "")
            guard let full = answer.row, full.isCompleteRow else { return }
            guard self.api(key.group)?.config.url == api.config.url else { return }
            patchListedSession(key) { $0 = full }
            agentSwitch.observeDetailRow(
                full,
                for: key,
                expectedEpoch: expectedEpoch,
                hubFeatures: features(key.group),
                onFollow: handleAgentSwitchFollow
            )
            flushOutbox()
        } catch {
            // Reconciles on the next push or retry.
        }
    }

    func handleAgentSwitchFollow(from oldKey: SessionKey, to nextKey: SessionKey) {
        moveDraft(from: oldKey, to: nextKey)
        if openChat == oldKey {
            openChat = nextKey
        }
    }

    /// Plans a new owner-composer send against `SwitchState.planSend(origin:id:)`.
    func applySwitchPlan(to msg: inout PendingMessage, key: SessionKey, isOwnerComposer: Bool) -> Bool {
        let origin: SwitchState.SendOrigin = isOwnerComposer ? .ownerComposer : .other
        let plan = agentSwitch.planSend(
            key,
            origin: origin,
            id: msg.id,
            session: latest(key),
            hubFeatures: features(key.group)
        )
        switch plan {
        case .ordinary:
            return false
        case .waitForSwitch:
            msg.state = .waiting
            msg.waitsForSwitch = true
            let epoch = agentSwitch.currentEpoch(for: key)
            Task { await self.refreshSwitchSessionRow(key, expectedEpoch: epoch) }
            return true
        case .handoff(let intent):
            msg.switchIntent = AgentSwitchAdapter.encodeIntent(intent)
            return false
        }
    }

    /// Re-encodes a persisted `SwitchSendIntent` after a retry rotates `msg.id`, and clears `switchDispatched`
    /// because the rotated UUID has not been posted to the hub yet.
    func rebindSwitchIntentForRotatedID(_ msg: inout PendingMessage) {
        guard let data = msg.switchIntent,
              let intent = AgentSwitchAdapter.decodeIntent(data) else { return }
        let rebound = intent.rebinding(clientMessageID: ClientMsgID(msg.id.uuidString))
        msg.switchIntent = AgentSwitchAdapter.encodeIntent(rebound)
        msg.switchDispatched = nil
    }

    /// Re-evaluates a waiting message that was held locally for `.waitForSwitch` before dispatching.
    /// Returns `true` when the message is ready to dispatch now, `false` when the outbox loop should stop for this chat.
    func prepareWaitingSwitchMessage(_ key: SessionKey, at index: Int) async -> Bool {
        let store = chat(key)
        guard store.pending.indices.contains(index), store.pending[index].waitsForSwitch == true else { return true }
        let msgID = store.pending[index].id
        if latest(key)?.isCompleteRow != true || agentSwitch.isBusy(for: key) {
            let epoch = agentSwitch.currentEpoch(for: key)
            await refreshSwitchSessionRow(key, expectedEpoch: epoch)
        }
        guard let currentIndex = store.pending.firstIndex(where: { $0.id == msgID }) else { return false }
        let plan = agentSwitch.planSend(
            key,
            origin: .ownerComposer,
            id: msgID,
            session: latest(key),
            hubFeatures: features(key.group)
        )
        switch plan {
        case .waitForSwitch:
            return false
        case .handoff(let intent):
            store.pending[currentIndex].switchIntent = AgentSwitchAdapter.encodeIntent(intent)
            store.pending[currentIndex].waitsForSwitch = nil
            saveOutbox()
            return true
        case .ordinary:
            store.pending[currentIndex].waitsForSwitch = nil
            store.pending[currentIndex].state = .failed
            store.pending[currentIndex].failure = String(localized: "The scheduled Agent switch changed or was cancelled. Review your message before sending again.")
            saveOutbox()
            return false
        }
    }

    /// Dispatches a pending outbox message that carries a persisted `SwitchSendIntent`.
    func sendSwitchHandoff(
        _ key: SessionKey,
        _ msg: PendingMessage,
        intent: SwitchSendIntent,
        clearDraft: String? = nil
    ) async -> SendOutcome {
        guard let api = api(key.group) else {
            noteFailure(key, msg.id, String(localized: "Can't reach the hub"))
            return .failed
        }
        // Before the first dispatch after an offline wait or relaunch, refresh the complete row first.
        if msg.switchDispatched != true || latest(key)?.isCompleteRow != true {
            let epoch = agentSwitch.currentEpoch(for: key)
            await refreshSwitchSessionRow(key, expectedEpoch: epoch)
        }
        guard let session = latest(key) else { return .waiting }

        // Consult an existing receipt before retrying an already-dispatched uncertain handoff.
        var receiptConfirmedMissingOrFailed = false
        if msg.switchDispatched == true {
            do {
                let state = try await api.opState(msg.id)
                if state == "done" {
                    agentSwitch.noteSendEchoed(key, id: msg.id)
                    return .sent
                }
                if state == "pending" {
                    return .waiting
                }
                receiptConfirmedMissingOrFailed = true
            } catch where error.isOffline || error.isTimeout || error.isGap {
                return .waiting
            } catch {
                // Hub did not answer `/api/v1/ops`: avoid a blind resend while the slot is uncertain.
                return .waiting
            }
        }

        let resumingSameSend = receiptConfirmedMissingOrFailed
            && agentSwitch.isResumingSameSend(
                key,
                intent: intent,
                session: session,
                hubFeatures: features(key.group)
            )
        let beginEffect: SwitchState.Effect? = resumingSameSend
            ? .postHandoff(intent)
            : agentSwitch.beginSend(
                key,
                intent: intent,
                session: session,
                hubFeatures: features(key.group)
            )
        guard case .postHandoff = beginEffect else {
            if agentSwitch.isBusy(for: key) { return .waiting }
            if msg.switchDispatched == true {
                let reason = String(localized: "It may have reached the computer already. Check the chat before sending it again.")
                noteFailure(key, msg.id, reason)
                if let i = chat(key).pending.firstIndex(where: { $0.id == msg.id }) {
                    chat(key).pending[i].mayHaveArrived = true
                }
                saveOutbox()
                return .failed
            }
            noteFailure(key, msg.id, String(localized: "The scheduled Agent switch changed or was cancelled. Review your message before sending again."))
            saveOutbox()
            return .failed
        }

        if let i = chat(key).pending.firstIndex(where: { $0.id == msg.id }) {
            chat(key).pending[i].switchDispatched = true
            saveOutbox()
        }

        let socket = socket(key.group)
        let receiptKey = SendReceipt.Key(group: key.group, kind: .message, id: msg.id.uuidString)
        sendReceipts.expect(receiptKey, target: .session(machineID: key.machineID, sessionID: key.sessionID))
        defer { sendReceipts.forget(receiptKey) }

        #if os(iOS)
        let holds = !session.assistant && msg.requiredEffort == nil && canManageHeld(key.group)
        #else
        let holds = false
        #endif
        let sendBody = APIClient.SendBody(
            text: HubNaming.outbound(msg.text, canonical: api.personaNaming),
            images: msg.images.isEmpty ? nil : msg.images,
            launcher: assistantLaunchers[key],
            model: assistantModels[key],
            clientMsgID: msg.id.uuidString,
            clearDraft: clearDraft ?? msg.editClearDraft,
            todoID: nil,
            via: msg.via,
            waitForEffort: session.agent == "claude" ? true : nil,
            editGroupID: msg.editGroupID,
            reuseImagesFromItemID: msg.reuseImagesFromItemID
        )
        let wrappedBody = SwitchMessageBody(sendBody, applySwitch: true)
        let path = api.sessionAPIPath(key) + "/messages"
        let headers = holds ? ["X-Persona-Features": UndeliveredMessage.agentHoldFeature] : [:]

        do {
            let (status, data) = try await OpRetry.untilDelivered(keepTrying: { socket?.takesWrites == true }) {
                try await api.postRawStatus(
                    path,
                    body: wrappedBody,
                    timeout: AgentSwitchAdapter.switchSendTimeout,
                    opID: msg.id,
                    extraHeaders: headers
                )
            }
            let switchResult = SwitchSendResult(status: status, body: data)
            let finishEffect = agentSwitch.finishSend(key, id: msg.id, result: switchResult)
            if case .refresh(let refreshSession) = finishEffect {
                let refreshKey = SessionKey(group: key.group, machineID: refreshSession.machineID.rawValue, sessionID: refreshSession.sessionID.rawValue)
                let epoch = agentSwitch.currentEpoch(for: refreshKey)
                Task { await self.refreshSwitchSessionRow(refreshKey, expectedEpoch: epoch) }
            }

            switch switchResult {
            case .accepted(_, let waitsOnComputer):
                if waitsOnComputer, visibleSession == key {
                    toast = Toast(String(localized: "Sent. The Agent will read it after the question on the computer is answered."))
                }
                return .sent
            case .kept:
                let reply = try? JSON.decoder.decode(APIClient.SendReply.self, from: data)
                keptUndelivered(key, msg.id, reply?.undelivered)
                return .kept
            case .refused(let failure, let restoreDraft):
                let reason = AgentSwitchAdapter.failureMessage(failure)
                if restoreDraft {
                    await restoreDraftFromSwitchRefusal(key, msg: msg, reason: reason)
                    return .failed
                }
                handleNonRestoringSwitchRefusal(key, msg: msg, failure: failure, data: data, reason: reason)
                return .failed
            case .uncertain:
                let fields = APIError.fields(in: data)
                if fields["delivered"] == "unknown" {
                    let reason = String(localized: "It may have reached the computer already. Check the chat before sending it again.")
                    noteFailure(key, msg.id, reason)
                    toast = Toast(reason, style: .error)
                    if let i = chat(key).pending.firstIndex(where: { $0.id == msg.id }) {
                        chat(key).pending[i].mayHaveArrived = true
                    }
                    saveOutbox()
                    return .failed
                }
                return .waiting
            }
        } catch let e as APIError where e.fields["delivered"] == "unknown" || e.code == OpReceipt.unknownCode || e.code == "op_id_reused" {
            let effect = agentSwitch.finishSend(key, id: msg.id, result: .uncertain)
            if case .refresh(let s) = effect {
                let rk = SessionKey(group: key.group, machineID: s.machineID.rawValue, sessionID: s.sessionID.rawValue)
                let epoch = agentSwitch.currentEpoch(for: rk)
                Task { await self.refreshSwitchSessionRow(rk, expectedEpoch: epoch) }
            }
            let reason = String(localized: "It may have reached the computer already. Check the chat before sending it again.")
            noteFailure(key, msg.id, reason)
            toast = Toast(reason, style: .error)
            if let i = chat(key).pending.firstIndex(where: { $0.id == msg.id }) {
                chat(key).pending[i].mayHaveArrived = true
            }
            saveOutbox()
            return .failed
        } catch where error.isOffline || error.isTimeout || error.isGap {
            let effect = agentSwitch.finishSend(key, id: msg.id, result: .uncertain)
            if case .refresh(let s) = effect {
                let rk = SessionKey(group: key.group, machineID: s.machineID.rawValue, sessionID: s.sessionID.rawValue)
                let epoch = agentSwitch.currentEpoch(for: rk)
                Task { await self.refreshSwitchSessionRow(rk, expectedEpoch: epoch) }
            }
            return .waiting
        } catch {
            let effect = agentSwitch.finishSend(key, id: msg.id, result: .uncertain)
            if case .refresh(let s) = effect {
                let rk = SessionKey(group: key.group, machineID: s.machineID.rawValue, sessionID: s.sessionID.rawValue)
                let epoch = agentSwitch.currentEpoch(for: rk)
                Task { await self.refreshSwitchSessionRow(rk, expectedEpoch: epoch) }
            }
            if let i = chat(key).pending.firstIndex(where: { $0.id == msg.id }) {
                chat(key).pending[i].mayHaveArrived = true
            }
            saveOutbox()
            noteFailure(key, msg.id, error.shown ?? error.localizedDescription)
            show(error)
            return .failed
        }
    }

    /// Restores the original text and attachments to the composer after confirmed non-delivery (`restoreDraft: true`).
    private func restoreDraftFromSwitchRefusal(_ key: SessionKey, msg: PendingMessage, reason: String) async {
        Haptics.error()
        let store = chat(key)
        store.settleSendFeedback(msg.id, state: .failed)
        store.pending.removeAll { $0.id == msg.id }
        saveOutbox()
        _ = await restoreQueued(key, QueuedDraft(msg.text, photoCount: msg.images.count), sent: msg.images, preservePayloads: true)
        toast = Toast(reason, style: .error)
    }

    private func handleNonRestoringSwitchRefusal(
        _ key: SessionKey,
        msg: PendingMessage,
        failure: SwitchFailure,
        data: Data,
        reason: String
    ) {
        let fields = APIError.fields(in: data)
        if let i = chat(key).pending.firstIndex(where: { $0.id == msg.id }) {
            chat(key).pending[i].refused = true
            chat(key).pending[i].failureCode = failure.code
        }
        noteFailure(key, msg.id, reason)
        if failure.code == "input_draft" {
            Haptics.attention()
            sendRefusal = SendRefusal(key: key, messageID: msg.id, draft: fields["draft"] ?? "", clearable: fields["clearable"])
        } else if failure.code == "dialog_open" {
            Haptics.attention()
            let head = fields["dialog"]?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            let msgText = head.isEmpty ? reason : String(localized: "The terminal is waiting on “\(head)”.")
            noteFailure(key, msg.id, msgText)
            toast = Toast(msgText, style: .error, action: Toast.Action(title: String(localized: "Open terminal")) { [weak self] in
                self?.terminalAsk = key
            })
        } else {
            Haptics.error()
            toast = Toast(reason, style: .error)
        }
    }
    #endif
}
