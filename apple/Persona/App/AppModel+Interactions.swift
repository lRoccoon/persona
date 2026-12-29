import Foundation
import PersonaWire

// Interaction card resolution, snapshot reconciliation, off-page card-session lookups, and delegated-answer
// coordination backed by `InteractionStore`.
extension AppModel {
    // MARK: Interaction reads & cell forwarding

    var pendingInteractions: [Interaction] { interactionStore.pendingInteractions }
    var livePendingInteractions: [Interaction] { interactionStore.livePendingInteractions }
    var aggregatePendingInteractions: [Interaction] { interactionStore.aggregatePendingInteractions }

    func interactions(for key: SessionKey) -> [Interaction] {
        interactionStore.interactions(
            for: key,
            protected: protectedSessionKeys,
            isLive: { self.sessionRegistry.index[$0] != nil }
        )
    }

    func refreshInteractionCells() {
        interactionStore.refreshInteractionCells()
    }

    func forgetEndedInteraction(_ ix: Interaction) {
        interactionStore.forgetEndedInteraction(ix)
    }

    func retainEndedInteractions(_ keep: (String) -> Bool) {
        interactionStore.retainEndedInteractions(keep)
    }

    // MARK: Card-session visibility lookup (#8584)

    private func listedSessionRows(_ group: String) -> [SessionKey: Session]? {
        if let rows = currentListedRows(group) { return rows }
        if let list = sessionLists.lists[group], !list.loaded { return interactionStore.lastListedRows[group] }
        return nil
    }

    /// The lists landed: their rows stand for the hub until the next landing (nil: an older hub, whose lists annotate
    /// hidden rows).
    func rememberListedRows(_ group: String) {
        guard let list = sessionLists.lists[group], list.loaded else { return }
        interactionStore.lastListedRows[group] = currentListedRows(group)
    }

    func forgetListedRows() { interactionStore.lastListedRows = [:] }

    private func currentListedRows(_ group: String) -> [SessionKey: Session]? {
        guard let list = sessionLists.lists[group], list.paged || list.complete else { return nil }
        var rows: [SessionKey: Session] = [:]
        for row in list.rows where rows[row.key] == nil { rows[row.key] = row }
        for (scope, page) in sessionLists.sections where scope.hub == group {
            for row in page.rows where rows[row.key] == nil { rows[row.key] = row }
        }
        return rows
    }

    /// Which session a pending card is shown by, for the pages, counts and badges alike.
    func cardSessionResolver() -> (SessionKey) -> Session? {
        var listed: [String: [SessionKey: Session]] = [:]
        var read: Set<String> = []
        return { [self] key in
            if read.insert(key.group).inserted, let rows = listedSessionRows(key.group) { listed[key.group] = rows }
            guard let rows = listed[key.group] else { return latest(key) ?? interactionStore.cardSessionRows[key] }
            return rows[key] ?? interactionStore.cardSessionRows[key] ?? latest(key)
        }
    }

    /// The session one pending card is shown by (`cardSessionResolver`).
    func cardSession(_ key: SessionKey) -> Session? { cardSessionResolver()(key) }

    /// The pending cards whose session is not directory-hidden, oldest first.
    var directoryVisibleInteractions: [Interaction] { directoryVisibleInteractions(reading: cardSessionResolver()) }

    private var visibilityWatchedSessions: Set<SessionKey> {
        var keys = Set(interactionStore.interactions.values.lazy.filter { !$0.isSessionless }.map(\.sessionKey))
        for s in allSessions where !s.assistant && s.countedState == .needsYou { keys.insert(s.key) }
        return keys
    }

    /// Asks for the rows of pending cards' sessions that no list holds, four at a time until each is answered.
    func lookUpCardSessions() {
        let keys = visibilityWatchedSessions
        if interactionStore.cardSessionRows.keys.contains(where: { !keys.contains($0) }) {
            interactionStore.cardSessionRows = interactionStore.cardSessionRows.filter { keys.contains($0.key) }
        }
        interactionStore.cardLookups = interactionStore.cardLookups.filter { keys.contains($0.key) }
        var listed: [String: Set<SessionKey>] = [:]
        for group in Set(keys.map(\.group)) {
            if let rows = listedSessionRows(group) { listed[group] = Set(rows.keys) }
        }
        let nowListed = keys.filter { listed[$0.group]?.contains($0) == true }
        for key in interactionStore.cardSessionsListed.subtracting(nowListed) where keys.contains(key) {
            if interactionStore.cardLookupsOut.contains(key) {
                interactionStore.cardLookupsStale.insert(key)
            } else {
                interactionStore.cardLookups[key] = InteractionStore.CardLookup(
                    nextAt: interactionStore.cardLookups[key]?.nextAt ?? .distantPast
                )
            }
        }
        interactionStore.cardSessionsListed = nowListed
        interactionStore.cardSessionsGone = interactionStore.cardSessionsGone.filter { keys.contains($0) && !nowListed.contains($0) }
        let now = Date()
        var wake: Date?
        for key in keys
        where interactionStore.cardLookupsOut.count < 4 && !interactionStore.cardLookupsOut.contains(key) && !nowListed.contains(key) {
            guard listed[key.group] != nil, let api = api(key.group), api.sessionLookup else { continue }
            let lookup = interactionStore.cardLookups[key] ?? InteractionStore.CardLookup()
            if lookup.answered || lookup.tries >= 4 { continue }
            if lookup.nextAt > now { wake = min(wake ?? lookup.nextAt, lookup.nextAt); continue }
            interactionStore.cardLookupsOut.insert(key)
            Task { [weak self] in
                let answer: Session??
                do { answer = .some(try await api.sessionListDetail(key, title: "")) } catch { answer = nil }
                guard let self else { return }
                self.interactionStore.cardLookupsOut.remove(key)
                let stale = self.interactionStore.cardLookupsStale.remove(key) != nil
                guard self.visibilityWatchedSessions.contains(key) else { return self.lookUpCardSessions() }
                if let answer {
                    self.interactionStore.cardLookups[key] = InteractionStore.CardLookup(
                        answered: !stale, nextAt: Date().addingTimeInterval(5)
                    )
                    self.interactionStore.cardSessionRows[key] = answer
                    if answer == nil {
                        self.interactionStore.cardSessionsGone.insert(key)
                    } else {
                        self.interactionStore.cardSessionsGone.remove(key)
                    }
                    self.countBadges()
                } else {
                    var failed = self.interactionStore.cardLookups[key] ?? InteractionStore.CardLookup()
                    failed.tries += 1
                    failed.nextAt = Date().addingTimeInterval(pow(2, Double(failed.tries - 1)))
                    self.interactionStore.cardLookups[key] = failed
                }
                self.lookUpCardSessions()
            }
        }
        if let wake, wake < interactionStore.cardLookupWake?.at ?? .distantFuture {
            interactionStore.cardLookupWake?.task.cancel()
            interactionStore.cardLookupWake = (wake, Task { [weak self] in
                guard (try? await Task.sleep(for: .seconds(max(0, wake.timeIntervalSinceNow)))) != nil else { return }
                self?.interactionStore.cardLookupWake = nil
                self?.lookUpCardSessions()
            })
        }
    }

    /// A `sessions_list` hint: re-query named card sessions at most every 5 s.
    func cardSessionsListChanged(_ group: String, _ changes: SessionListChanges?) {
        let now = Date()
        for key in interactionStore.cardLookupsOut where key.group == group && changes?.names(key) == true {
            interactionStore.cardLookupsStale.insert(key)
        }
        var stale = false
        for (key, lookup) in interactionStore.cardLookups where key.group == group && (lookup.answered || lookup.tries > 0) {
            guard changes?.names(key) ?? (lookup.answered && lookup.nextAt < now.addingTimeInterval(-25)) else { continue }
            interactionStore.cardLookups[key] = InteractionStore.CardLookup(
                nextAt: lookup.answered ? lookup.nextAt : max(lookup.nextAt, now.addingTimeInterval(5))
            )
            stale = true
        }
        if stale { lookUpCardSessions() }
    }

    // MARK: Interaction snapshot reconciliation & live events

    /// One group's pending interactions (the other groups' stay). `askedAt`: when the hub was asked for this list; the
    /// pushes delivered before then that it does not have are over (#3513).
    func replaceInteractions(_ group: String, _ list: [Interaction], askedAt: Date? = nil) {
        let sourceObservedAt = askedAt ?? .now
        let currentMap = interactionStore.interactions
        var all = currentMap.filter { $0.value.group != group }
        for ix in list where !interactionStore.endedInteraction(ix) {
            if let current = all[ix.uid] ?? currentMap[ix.uid] {
                if interactionStore.laterOccurrence(interactionStore.occurrence(ix), than: interactionStore.occurrence(current)) {
                    interactionStore.answerDeliveryChangedAt[ix.uid] = ix.answerDelivery == nil ? nil : .now
                    interactionStore.interactionSourceObservedAt[ix.uid] = sourceObservedAt
                    all[ix.uid] = ix
                } else {
                    var updated = current
                    if interactionStore.sameOccurrence(interactionStore.occurrence(ix), interactionStore.occurrence(current)) {
                        if (askedAt ?? .distantFuture) >= (interactionStore.answerDeliveryChangedAt[ix.uid] ?? .distantPast) {
                            updated.answerDelivery = ix.answerDelivery
                            updated.canQueueAnswer = ix.canQueueAnswer
                            interactionStore.noteAnswerDelivery(updated, replacing: current)
                        }
                        if sourceObservedAt >= (interactionStore.interactionSourceObservedAt[ix.uid] ?? .distantPast) {
                            updated.terminalOnly = ix.terminalOnly
                            updated.answerIn = ix.answerIn
                            updated.questionSourceUnavailable = ix.questionSourceUnavailable
                            updated.requiresReview = ix.requiresReview
                            if let card = ix.card { updated.card = card }
                            interactionStore.interactionSourceObservedAt[ix.uid] = sourceObservedAt
                        }
                    }
                    all[ix.uid] = updated
                }
            } else {
                if ix.answerDelivery != nil { interactionStore.answerDeliveryChangedAt[ix.uid] = .now }
                interactionStore.interactionSourceObservedAt[ix.uid] = sourceObservedAt
                all[ix.uid] = ix
            }
        }
        let new = all.values.filter { ix in
            guard let previous = currentMap[ix.uid] else { return true }
            return interactionStore.laterOccurrence(interactionStore.occurrence(ix), than: interactionStore.occurrence(previous))
        }
        let changed = all.count != currentMap.count || all.contains { entry in
            guard let previous = currentMap[entry.key] else { return true }
            return previous != entry.value
                || !interactionStore.sameOccurrence(interactionStore.occurrence(previous), interactionStore.occurrence(entry.value))
        }
        if changed { interactionStore.interactions = all }
        for ix in new { noteScreenCard(ix, live: false) }
        if let askedAt {
            interactionStore.interactionsListedAt[group] = askedAt
            withdrawStaleNotifications()
        }
    }

    func receiveLiveInteraction(_ ix: Interaction) {
        guard !interactionStore.endedInteraction(ix) else { return }
        if let current = interactionStore.interactions[ix.uid],
           interactionStore.laterOccurrence(interactionStore.occurrence(current), than: interactionStore.occurrence(ix)) {
            return
        }
        let announces = Self.announcesInteraction(ix, replacing: interactionStore.interactions[ix.uid])
        if let current = interactionStore.interactions[ix.uid],
           interactionStore.sameOccurrence(interactionStore.occurrence(ix), interactionStore.occurrence(current)) {
            interactionStore.noteAnswerDelivery(ix, replacing: current)
        } else {
            interactionStore.answerDeliveryChangedAt[ix.uid] = ix.answerDelivery == nil ? nil : .now
        }
        interactionStore.interactionSourceObservedAt[ix.uid] = .now
        interactionStore.interactions[ix.uid] = ix
        noteScreenCard(ix, live: true)
        if announces { Haptics.attention() }
        summariesChanged()
    }

    func receiveInteractionResolved(_ id: String, assistant: AssistantAnswer?, group: String) {
        if withdrawTodoAsk(id, group: group) { return }
        let uid = group.isEmpty ? id : group + "|" + id
        interactionStore.endedInteractionIDs.insert(uid)
        interactionStore.answering.hubEnded(uid)
        if interactionStore.answerAttempts.progress(uid) != .sending { interactionStore.answerAttempts.finishEvent(uid) }
        if let assistant, let ix = interactionStore.interactions[uid] { interactionStore.keepDelegated(ix, assistant) }
        interactionStore.interactions[uid] = nil
        summariesChanged()
    }

    func interactionResolvedOccurrence(_ id: String, assistant: AssistantAnswer?, createdAt: String, group: String) {
        let uid = group.isEmpty ? id : group + "|" + id
        let ended = InteractionStore.InteractionOccurrence(wire: createdAt, date: JSON.parseDate(createdAt))
        if interactionStore.hasLaterOccurrence(uid, than: ended) { return }
        interactionStore.markEndedOccurrence(uid, ended)
        interactionStore.answering.hubEnded(uid, occurrence: createdAt)
        if interactionStore.answerAttempts.progress(uid) != .sending {
            interactionStore.answerAttempts.finishEvent(uid, occurrence: createdAt)
        }
        if let assistant, let ix = interactionStore.interactions[uid] { interactionStore.keepDelegated(ix, assistant) }
        interactionStore.interactions[uid] = nil
        summariesChanged()
    }

    // MARK: Actions & resolution

    /// Whether the app may answer a card (#4059).
    func canAnswer(_ ix: Interaction) -> Bool { ix.canAnswer(session: session(ix.sessionKey)) }

    /// Whether the app may act on a pending card (#42000).
    func canActOnCard(_ ix: Interaction) -> Bool {
        let current = interactionStore.interactions[ix.uid] ?? ix
        return current.answerableHere && !current.answerLocked && canAnswer(current)
    }

    /// Publishes a `web_publish` card's draft only when the app may answer that card (`canActOnCard`, #42000).
    func publishArtifactDraft(
        for ix: Interaction,
        id: WebPublishing.DraftID,
        expectedRevision: Int64,
        contentSHA256: String,
        lifetime: WebPublishing.Lifetime? = nil,
        autoUpdate: Bool
    ) async throws -> WebPublishing.Artifact? {
        guard canActOnCard(ix), let client = api(ix.group) else { return nil }
        return try await client.publishArtifactDraft(
            id: id,
            expectedRevision: expectedRevision,
            contentSHA256: contentSHA256,
            lifetime: lifetime,
            autoUpdate: autoUpdate
        )
    }

    /// Declines a `web_publish` card's draft only when the app may answer that card (`canActOnCard`, #42000).
    func declineArtifactDraft(
        for ix: Interaction,
        id: WebPublishing.DraftID,
        expectedRevision: Int64
    ) async throws -> WebPublishing.Draft? {
        guard canActOnCard(ix), let client = api(ix.group) else { return nil }
        return try await client.declineArtifactDraft(id: id, expectedRevision: expectedRevision)
    }

    /// Why the app can't answer the card, said under it (#6868); nil where it can.
    func answerBlock(_ ix: Interaction) -> AnswerBlock? { ix.answerBlock(session: session(ix.sessionKey)) }

    /// This device's answer to the card is on its way (the card is hidden meanwhile).
    func isAnswering(_ uid: String) -> Bool { interactionStore.answering.contains(uid) }

    /// The card's answer is on its way or failed (a question card stays in place meanwhile, #6279).
    func answerProgress(_ uid: String) -> AnswerAttempts.Progress? { interactionStore.answerAttempts.progress(uid) }

    /// Why the card's answer failed, while it shows the error and Retry.
    func answerFailure(_ uid: String) -> String? {
        if case .failed(let message)? = interactionStore.answerAttempts.progress(uid) { return message }
        return nil
    }

    /// Sends a failed question's answer again, with the op id it had.
    func retryAnswer(_ ix: Interaction) async {
        guard let r = interactionStore.answerAttempts.retryable(ix.uid) else { return }
        await resolve(ix, r)
    }

    func resolve(_ ix: Interaction, _ r: Resolution, handoffCard: Bool = false) async {
        let current = interactionStore.interactions[ix.uid] ?? ix
        guard current.answerableHere, !current.answerLocked,
              canAnswer(current) || (current.codexSourceBlock == nil && current.isLocalResolution(r)),
              let api = api(ix.group) else { return }
        if let phrase = r.ownerApprovalPhrase {
            guard ix.ownerApprovalPhrase == phrase else { return }
        }
        let handoff = ix.isSecretHandoff && r.allow == true
        if handoff && !handoffCard {
            toast = Toast(String(localized: "Approve it on its card in the chat."), style: .error)
            return
        }
        let env = SecretRunRequest(ix.toolInput)?.delivery == "env" && r.allow == true
        if env && !handoffCard {
            toast = Toast(String(localized: "Approve it on its card in the chat."), style: .error)
            return
        }
        guard connection.networkUp else { notDone(); return }
        guard !interactionStore.hasLaterOccurrence(ix) else { return }
        let keepsCard = ix.kind == .question || r.ownerApprovalPhrase != nil || ix.usesOutboundPermissionForm
        let attemptOccurrence = ix.createdAtWire
        let startedAt = Date.now
        guard let op = interactionStore.answerAttempts.begin(ix.uid, r, occurrence: attemptOccurrence) else { return }
        if !keepsCard {
            interactionStore.markEndedInteraction(ix)
            interactionStore.interactions[ix.uid] = nil
        }
        interactionStore.answering.begin(ix.uid, occurrence: attemptOccurrence)
        defer { interactionStore.answering.finish(ix.uid, occurrence: attemptOccurrence) }
        func over() -> Bool {
            guard interactionStore.answerAttempts.finish(ix.uid, op: op), !interactionStore.hasLaterOccurrence(ix) else { return false }
            interactionStore.markEndedInteraction(ix)
            interactionStore.interactions[ix.uid] = nil
            return true
        }
        func awaitingDelivery(_ delivery: AnswerDelivery) -> Bool {
            guard interactionStore.answerAttempts.finish(ix.uid, op: op),
                  let current = interactionStore.interactions[ix.uid],
                  interactionStore.sameOccurrence(interactionStore.occurrence(ix), interactionStore.occurrence(current)) else { return false }
            if (interactionStore.answerDeliveryChangedAt[ix.uid] ?? .distantPast) <= startedAt, current.answerDelivery != delivery.rawValue {
                var updated = current
                updated.answerDelivery = delivery.rawValue
                interactionStore.noteAnswerDelivery(updated, replacing: current)
                interactionStore.interactions[ix.uid] = updated
            }
            return true
        }
        do {
            if let phrase = r.ownerApprovalPhrase {
                _ = try await OpRetry.untilDelivered { () async throws -> Bool in
                    try await api.replyOwnerApproval(ix, phrase: phrase, opID: op)
                    return true
                }
                guard over() else { return }
                Haptics.success()
                return
            }
            let res = try await OpRetry.untilDelivered {
                try await api.resolve(ix.id, r, opID: op, occurrence: attemptOccurrence,
                                      handoffCard: (handoff || env) && handoffCard, secretRunEnv: env && handoffCard,
                                      canQueue: ix.canQueueAnswer == true)
            }
            guard interactionStore.answerAttempts.owns(ix.uid, op: op) else { return }
            guard !interactionStore.hasLaterOccurrence(ix) else {
                interactionStore.answerAttempts.finish(ix.uid, op: op)
                return
            }
            if res.status == AnswerDelivery.queued.rawValue {
                _ = awaitingDelivery(.queued)
                return
            }
            if res.already == true, let existing = res.resolution, existing.answeredBy == AssistantAnswer.assistant, ix.kind == .question {
                interactionStore.keepDelegated(ix, AssistantAnswer(answers: existing.answers ?? [:], reason: existing.reason ?? ""))
            } else if res.already == true, let existing = res.resolution {
                let lines = Answered.answerLines(ix, existing)
                let text = (lines.first?.answer.isEmpty == false) ? String(localized: "Already answered: \(lines.first!.answer)") : String(localized: "Already answered")
                toast = Toast(text, style: .success)
            }
            guard over() else { return }
            if r.cancel == true, res.already != true || res.resolution?.cancel == true, let closed = Answered.answerLines(ix, r).first {
                toast = Toast(closed.answer, style: .success)
            }
            Haptics.success()
        } catch let e as APIError where e.code == "prompt_changed" {
            guard interactionStore.answerAttempts.owns(ix.uid, op: op) else { return }
            guard !interactionStore.hasLaterOccurrence(ix) else {
                interactionStore.answerAttempts.finish(ix.uid, op: op)
                return
            }
            interactionStore.answerAttempts.finish(ix.uid, op: op)
            putBack(ix, occurrence: attemptOccurrence)
            Haptics.attention()
            toast = Toast(String(localized: "The dialog in the terminal changed, so no keys were pressed. Check the new one and answer again."), style: .error)
        } catch let e as APIError where e.status == 409 && (e.code == AnswerDelivery.unconfirmed.rawValue || e.code == "answer_unconfirmed") {
            guard awaitingDelivery(.unconfirmed) else { return }
            show(e)
        } catch let e as APIError where e.code == "codex_answer_gone" {
            guard over() else { return }
            toast = Toast(String(localized: "The answer could not be delivered because the Agent ended or the question is no longer open."), style: .error)
        } catch let e as APIError where e.status == 410 {
            guard interactionStore.answerAttempts.owns(ix.uid, op: op) else { return }
            let reason = Answered.endedText(e.fields["status"])
            guard over() else { return }
            toast = Toast(reason, style: .error)
        } catch {
            guard interactionStore.answerAttempts.owns(ix.uid, op: op) else { return }
            if interactionStore.hasLaterOccurrence(ix) || interactionStore.interactions[ix.uid]?.answerDeliveryState?.blocksAnswer == true {
                interactionStore.answerAttempts.finish(ix.uid, op: op)
            } else if keepsCard, interactionStore.answering.putsBack(ix.uid, occurrence: attemptOccurrence),
                      interactionStore.interactions[ix.uid] != nil, !error.isOffline, !error.isQuiet {
                let message = OutboundSenderError.localizedMessage(for: error) ?? error.localizedDescription
                interactionStore.answerAttempts.fail(ix.uid, message, occurrence: attemptOccurrence)
                Haptics.error()
            } else {
                interactionStore.answerAttempts.finish(ix.uid, op: op)
                putBack(ix, occurrence: attemptOccurrence)
                show(error)
            }
        }
    }

    private func putBack(_ ix: Interaction, occurrence attemptOccurrence: String? = nil) {
        guard interactionStore.answering.putsBack(ix.uid, occurrence: attemptOccurrence),
              !interactionStore.hasLaterOccurrence(ix) else { return }
        if interactionStore.endedInteractionIDs.contains(ix.uid), interactionStore.occurrence(ix).date != nil { return }
        interactionStore.forgetEndedInteraction(ix)
        interactionStore.interactions[ix.uid] = ix
    }

    // MARK: Questions the assistant answered (#544)

    func delegated(for key: SessionKey) -> [DelegatedAnswer] {
        interactionStore.delegated(for: key)
    }

    func dropDelegated(_ uid: String) {
        interactionStore.dropDelegated(uid)
    }

    func canChangeAnswer(_ d: DelegatedAnswer) -> Bool {
        session(d.interaction.sessionKey)?.canSend == true
    }

    func reanswer(_ d: DelegatedAnswer, answers: [String: String]) async -> String? {
        guard let api = api(d.interaction.group) else { return String(localized: "Can't reach the hub. That action didn't go through.") }
        do {
            try await api.reanswer(d.interaction.id, answers: answers, manager: d.interaction.manager)
        } catch {
            return Delegated.reanswerError(error)
        }
        interactionStore.noteReanswer(d.id, answers)
        Haptics.success()
        toast = Toast(String(localized: "Your new answer was sent to the agent"), style: .success)
        return nil
    }
}
