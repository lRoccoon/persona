import Foundation
import PersonaWire

/// Where a message sent from an assistant card sits relative to the card it answers (`card-reply-plan-b`,
/// `docs/assistant/assistant-views.md` "Card replies in the chat"): presentation-only metadata that never changes
/// stored transcript text, model context, or chat search.
nonisolated struct CardReplyPlace: Equatable, Sendable {
    /// The card is right above: the previous visible line is the reply (or live card) that drew it, nothing in between.
    var attached: Bool
    /// The loaded chat line ID holding the card so a receipt can scroll back to it; nil when not in the loaded lines.
    var cardLineID: String?

    var loaded: Bool { cardLineID != nil }
}

/// How a user message should be drawn when it may carry a strict `<persona-action>` tag.
nonisolated enum CardReplyPresentation: Equatable, Sendable {
    /// Keep the full user bubble (ordinary message, outbox/pending/undelivered, editing, quoting, forwarding, external).
    case bubble
    /// Right under its card with no attachments: one quiet line ("Chosen · Show full text").
    case attached(AssistantActionSource.Parsed)
    /// Anywhere else or carrying photos/files/contexts: a right-aligned one-line receipt ("Answered on a card · …").
    case receipt(AssistantActionSource.Parsed, cardLineID: String?)
}

/// Local expand/collapse state for a card reply note: starts collapsed, opens on tap, closes on a second tap.
nonisolated struct CardReplyDisclosureState: Equatable, Sendable {
    private(set) var isExpanded = false

    mutating func toggle() {
        isExpanded.toggle()
    }

    mutating func collapse() {
        isExpanded = false
    }
}

/// Pure logic for `<persona-action>` card replies: card-key resolution, adjacency matching against loaded chat lines,
/// summary/value formatting, and bubble-vs-note presentation rules.
enum CardReplyPlacement {
    /// The text item a body card key names (`<item id>/<n>`), or the key itself for a live card (`view_…`).
    nonisolated static func cardItemID(of view: String) -> String {
        guard let slash = view.lastIndex(of: "/"), slash > view.startIndex else { return view }
        return String(view[..<slash])
    }

    /// Form values in deterministic key order for display and summary formatting.
    nonisolated static func sortedValues(_ values: [String: String]) -> [(key: String, value: String)] {
        values.sorted { $0.key < $1.key }.map { (key: $0.key, value: $0.value) }
    }

    /// One line naming what was chosen: the reply's first non-empty line, then non-empty form values not already in it.
    nonisolated static func summary(text: String, values: [String: String]) -> String {
        let first = text
            .split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .first { !$0.isEmpty } ?? ""
        let rest = sortedValues(values)
            .map { $0.value.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty && !first.contains($0) }
        var parts: [String] = []
        if !first.isEmpty { parts.append(first) }
        parts.append(contentsOf: rest)
        return parts.joined(separator: " · ")
    }

    /// Chooses whether a user message renders as a full bubble, an attached quiet line, or a right-aligned receipt.
    nonisolated static func presentation(
        row: UserRowText,
        place: CardReplyPlace?,
        isOutbox: Bool = false,
        isEditing: Bool = false,
        hasExternalSource: Bool = false
    ) -> CardReplyPresentation {
        guard let source = row.cardSource, !isOutbox, !isEditing, !hasExternalSource else { return .bubble }
        let hasQuote = row.refs.contains(where: { $0.kind == "quote" })
            || !row.comments.isEmpty
            || row.lead != nil
            || MessageComments.splitQuote(row.shown) != nil
        let hasForward = row.refs.contains(where: \.isForward)
        guard !hasQuote, !hasForward else { return .bubble }
        let hasAttachmentsOrContext = !row.refs.isEmpty || !row.images.isEmpty || !row.attached.isEmpty || !row.chips.isEmpty
        if place?.attached == true && !hasAttachmentsOrContext {
            return .attached(source)
        }
        return .receipt(source, cardLineID: place?.cardLineID)
    }

    /// Maps each card-reply user item ID to its place relative to its card in `lines` (oldest first).
    /// A day divider between a card and its answer does not break adjacency; any other visible row does.
    static func places(in lines: [ChatLine]) -> [String: CardReplyPlace] {
        var replies: [(index: Int, itemID: String, view: String)] = []
        for (index, line) in lines.enumerated() {
            guard case .row(.user(let item)) = line.content,
                  let source = AssistantActionSource.parse(item.text ?? "") else { continue }
            replies.append((index: index, itemID: item.id, view: source.view))
        }
        guard !replies.isEmpty else { return [:] }

        var lineByItemID: [String: String] = [:]
        var lineByLiveViewID: [String: String] = [:]
        for line in lines {
            switch line.content {
            case .row(.assistant(let item)):
                if lineByItemID[item.id] == nil { lineByItemID[item.id] = line.id }
            case .answerPart(let item, _, _, _):
                if lineByItemID[item.id] == nil { lineByItemID[item.id] = line.id }
            case .feed(let feed) where feed.kind == .view:
                if let ref = feed.ref, !ref.isEmpty, feed.assistantView?.pin != .top, lineByLiveViewID[ref] == nil {
                    lineByLiveViewID[ref] = line.id
                }
            default:
                break
            }
        }

        var out: [String: CardReplyPlace] = [:]
        out.reserveCapacity(replies.count)
        for reply in replies {
            let itemID = cardItemID(of: reply.view)
            let cardLineID = lineByItemID[itemID] ?? lineByLiveViewID[reply.view]
            let prev = previousVisibleLine(before: reply.index, in: lines)
            let attached = prev.map { holdsCard($0, cardItemID: itemID, rawView: reply.view) } ?? false
            out[reply.itemID] = CardReplyPlace(attached: attached, cardLineID: cardLineID)
        }
        return out
    }

    private static func previousVisibleLine(before index: Int, in lines: [ChatLine]) -> ChatLine? {
        var i = index - 1
        while i >= 0 {
            if case .day = lines[i].content {
                i -= 1
                continue
            }
            return lines[i]
        }
        return nil
    }

    private static func holdsCard(_ line: ChatLine, cardItemID: String, rawView: String) -> Bool {
        switch line.content {
        case .row(.assistant(let item)):
            return item.id == cardItemID
        case .answerPart(let item, _, _, _):
            return item.id == cardItemID
        case .feed(let feed):
            return feed.kind == .view && feed.ref == rawView && feed.assistantView?.pin != .top
        default:
            return false
        }
    }
}
