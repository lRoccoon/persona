import Foundation
import PersonaWire

/// The live choices that affect follow-up delivery. Even an omitted steer is part of the hub's receipt.
nonisolated struct FollowUpDelivery: Hashable, Codable, Sendable {
    let steer: Bool?
    let launcher: String?
    let model: String?
}

/// A message on its way: shown at once, the request runs in the background.
nonisolated struct PendingMessage: Identifiable, Hashable, Codable, Sendable {
    /// waiting: no network or no hub; it goes by itself once the app is connected and caught up (AppModel.flushOutbox).
    enum State: Hashable, Codable, Sendable { case sending, sent, failed, waiting }
    /// An Agent hand-off's filing intent, restored with the outbox so delivery after an app relaunch still files the item.
    struct InboxHandOff: Hashable, Codable, Sendable {
        let itemID: String
        let manager: String?
        /// The inbox the item came from; its Agent can be on another hub. The pairing survives regrouping.
        var sourceGroup: String? = nil
        var sourcePairing: String? = nil
        var filed = false
    }
    var id = UUID() {
        didSet { if id != oldValue { delivery = nil } }
    }
    var text: String
    var images: [ImagePayload]
    var state: State = .sending
    /// Why the last send failed, kept with the message so a caller waiting through outbox retries can show the reason.
    var failure: String?
    /// The hub's structured refusal (`shell_waiting`), kept so only messages that start definitely refused can be resent.
    var failureCode: String?
    var inboxHandOff: InboxHandOff?
    /// When it was written, in whole seconds (it survives the outbox's JSON as it is); nil in outboxes saved before this
    /// was kept.
    var createdAt: Date? = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))
    /// The send broke off while the message was being typed (delivered: unknown): it may be on the computer. A resend
    /// the user asks for goes with a new id, or the hub would answer it from the first one.
    var mayHaveArrived: Bool?
    /// The hub refused it with nothing typed (delivered: none: a draft in the computer's input box, a dialog…) and
    /// answers its id with that refusal from then on: Resend and Clear and Send go with a new id (#6425).
    var refused: Bool?
    /// When its sends started coming back waiting while its group's link was up (AppModel.settleSend, `OutboxWait`);
    /// in memory only: a relaunch starts the run again.
    var stalledSince: Date?
    /// How the app wrote it when the user did not type it (a card's button): sent with it, so it never counts as the
    /// user's own words for a secret hand-off's Always rule.
    var via: APIClient.MessageVia?
    /// It was written while the agent worked (the composer's queue mode): the queue strip draws it, not the chat
    /// (`QueuePlacement`, #1461). nil for one written while the agent was idle, and in outboxes saved before this.
    var queuedMode: Bool?
    /// The composer's choice, subject to live guards until the first dispatch.
    var steer: Bool?
    /// Absent until dispatch. A new ID after refusal gets its own decision.
    var delivery: FollowUpDelivery?
    /// The latest effort choice seen while this message waited. Kept across app and node restarts.
    var requiredEffort: String?
    /// In-place edit branch group returned by Phase-1 rewind (`edit_group_id`, #18238). Preserved across retries.
    var editGroupID: String? = nil
    /// Source item ID whose images the server reuses on an in-place edit (`reuse_images_from_item_id`, #18238).
    var reuseImagesFromItemID: String? = nil
    /// Draft text to clear in a terminal Claude input box on Phase-2 send or retry (`clear_draft`, #18238).
    var editClearDraft: String? = nil
    /// Serialized `PersonaAgentSwitch.SwitchSendIntent` captured at send time (`planSend`); optional for older outbox entries.
    var switchIntent: Data? = nil
    /// Waiting locally while a pending engine switch write or complete-row reconciliation settles (`.waitForSwitch`).
    var waitsForSwitch: Bool? = nil
    /// Persisted once the handoff send has been dispatched to the Hub so reconnect/relaunch checks receipts before retry.
    var switchDispatched: Bool? = nil
    /// Whether a request with it ever left for the hub. false: never, so nothing in the chat can be it (`arrived`). It turns
    /// true, on disk too, before the first request leaves, and stays so for a message sent again after an unknown outcome:
    /// the first try's copy may still come in. nil where it is not known (an outbox saved before this was kept).
    var dispatched: Bool?
    /// A line of the chat with its words and no id came in, and nobody knows whether it is this message (a request left, no
    /// answer came): the hub is asked before it goes again or its bubble does (`AppModel.askAboutSeen`).
    var wordsSeen: Bool?

    private enum CodingKeys: String, CodingKey {
        case id, text, images, state, failure, failureCode, inboxHandOff, createdAt, mayHaveArrived, refused, via, queuedMode, steer, delivery, requiredEffort
        case editGroupID, reuseImagesFromItemID, editClearDraft
        case switchIntent, waitsForSwitch, switchDispatched, dispatched, wordsSeen
    }

    /// The hub refused it with nothing typed, and answers its id with that refusal from then on: it goes again as a message
    /// that has not been out yet.
    mutating func renewAfterRefusal() {
        id = UUID()
        refused = nil
        dispatched = false
    }

    /// Only on this phone as far as it knows: failed, or waiting for the network. Deleting it (its long press, its mark's
    /// menu) drops the bubble and its outbox entry and sends nothing (#4626). One being sent may be arriving and a sent
    /// one is the hub's: neither can be deleted.
    var onlyHere: Bool { state == .failed || state == .waiting }

    /// Comparable form: what the transcript keeps of it — the phone's image note, pasted wrappers and Claude's
    /// "[Image #21]" placeholders removed, whitespace ignored, and a context or file block read under either
    /// generation's tag name (historical transcripts may keep the previous tag).
    private static let normalized = TextMemo<String>(limit: 512)

    static func normalize(_ s: String) -> String {
        normalized(s) { s in
            var t = s.replacingOccurrences(of: #"(<\s*/?\s*)"# + HubNaming.productPattern + #"-(context|file)"#,
                                           with: "$1persona-$2", options: .regularExpression)
            for pattern in [#"<attached_images>[\s\S]*?</attached_images>"#, #"<[\\/]*pasted_content[^>]*>"#, #"\[Image #\d+\]"#, #"\s+"#] {
                t = t.replacingOccurrences(of: pattern, with: "", options: .regularExpression)
            }
            return t
        }
    }

    /// This transcript item is the message. An item the hub tied to a message (`Item.clientMsgID`) is the one with that
    /// id, whatever its role, kind or words (a rewritten text, the notice `/compact` became), and no other: two "Continue"
    /// each take their own bubble. One it tied to none: a user message that arrived after it was written (two minutes'
    /// slack for the computer's clock), with its text — when the page cut a long one, its start. An older message with
    /// the same words (a second "Continue") is not it: the bubble of one never sent stayed gone. Nor is any item one that
    /// never left this device (`dispatched`): the same words typed on the computer while the phone was offline took it for
    /// arrived, and it was never sent. Nor one the hub refused with nothing typed: its bubble is where Retry is.
    static func arrived(_ p: PendingMessage, as item: Item) -> Bool {
        if let tied = tied(item, to: p.id) { return tied }
        if p.dispatched == false || p.refused == true { return false }
        guard item.role == "user", item.kind == .text, Injected.of(item) == nil, MessageSource.of(item) == nil else { return false }
        if let created = p.createdAt, let ts = item.ts, ts < created.addingTimeInterval(-120) { return false }
        guard item.fullSize != nil else { return same(item.text ?? "", p.text) }
        let start = normalize(item.cutText), whole = normalize(p.text)
        return start.count >= 8 && whole.hasPrefix(start)
    }

    /// Whether the hub says this item came from the message with this id; nil when it says nothing (older hubs, or
    /// the node could not tie it) and only the words can tell. The app sends `uuidString` (upper case): compared
    /// ignoring case.
    static func tied(_ item: Item, to id: UUID) -> Bool? {
        item.clientMsgID.map { $0.caseInsensitiveCompare(id.uuidString) == .orderedSame }
    }

    /// The transcript's copy of a message sent from here (equal once normalized, or one containing the other:
    /// Claude adds placeholders and the phone adds notes). Containing only counts for longer texts: a pending "ok"
    /// was taken for any message with ok in it.
    static func same(_ a: String, _ b: String) -> Bool {
        let x = normalize(a), y = normalize(b)
        guard !x.isEmpty, !y.isEmpty else { return false }
        return x == y || (min(x.count, y.count) >= 8 && (x.contains(y) || y.contains(x)))
    }
}

nonisolated extension Character {
    var isCJK: Bool {
        guard let v = unicodeScalars.first?.value else { return false }
        return (0x2E80...0x9FFF).contains(v) || (0xF900...0xFAFF).contains(v) || (0xFF00...0xFFEF).contains(v) || (0x3000...0x303F).contains(v)
    }
}
