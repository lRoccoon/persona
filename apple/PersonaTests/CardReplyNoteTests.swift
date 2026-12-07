import Foundation
import PersonaKit
import PersonaWire
import Testing
@testable import Persona

/// Plan B card replies (`card-reply-plan-b`, `docs/assistant/assistant-views.md` "Card replies in the chat"):
/// strict `<persona-action>` tag parsing, adjacency against loaded chat lines, summary & value formatting,
/// expand/collapse disclosure state, and exclusions for outbox/editing/quoting/forwarding/ordinary messages.
struct CardReplyNoteTests {
    private static func actionTag(view: String, action: String, values: [String: String] = [:]) -> String {
        let pairs = values.sorted { $0.key < $1.key }.map { key, value in
            let k = key.replacingOccurrences(of: "\"", with: "\\\"")
            let v = value.replacingOccurrences(of: "\"", with: "\\\"")
            return "\"\(k)\":\"\(v)\""
        }.joined(separator: ",")
        return "\n<persona-action view=\"\(view)\" action=\"\(action)\">{\"values\":{\(pairs)}}</persona-action>"
    }

    private static func item(_ id: String, seq: Int, role: String, text: String) -> Item {
        Item(id: id, seq: seq, ts: nil, role: role, kind: .text, text: text,
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    private static let cardText = "Pick one:\n\n```persona-view\n{\"fallback\":\"Pick one\",\"sections\":[]}\n```"
    private static let formReply = "Book it\nDate: 2026-12-24\nGuests: 3" +
        actionTag(view: "a1/0", action: "submit", values: ["date": "2026-12-24", "guests": "3"])

    // MARK: - Tag parsing & card key resolution

    @Test func parsesStrictActionTagAndRejectsOrdinaryOrMalformedMessages() throws {
        let parsed = try #require(AssistantActionSource.parse(Self.formReply))
        #expect(parsed.text == "Book it\nDate: 2026-12-24\nGuests: 3")
        #expect(parsed.view == "a1/0")
        #expect(parsed.action == "submit")
        #expect(parsed.values == ["date": "2026-12-24", "guests": "3"])
        #expect(!parsed.html)

        // Mid-text or malformed tags stay ordinary text.
        let midText = "see <persona-action view=\"a1/0\" action=\"x\">{\"values\":{}}</persona-action> here\nok"
        #expect(AssistantActionSource.parse(midText) == nil)
        #expect(AssistantActionSource.parse("Just a normal message") == nil)
    }

    @Test func extractsCardItemIDFromBodyAndLiveViewKeys() {
        #expect(CardReplyPlacement.cardItemID(of: "item#0/2") == "item#0")
        #expect(CardReplyPlacement.cardItemID(of: "a/b/3") == "a/b")
        #expect(CardReplyPlacement.cardItemID(of: "view_live_1") == "view_live_1")
        #expect(CardReplyPlacement.cardItemID(of: "/leading") == "/leading")
        #expect(CardReplyPlacement.cardItemID(of: "-pages/pg_3f9a1c0d5e7b2a41") == "-pages")
    }

    // MARK: - Summary & form value formatting

    @Test func formatsSummaryFromFirstLineAndDeduplicatedSortedValues() {
        #expect(
            CardReplyPlacement.summary(
                text: "Book it\nDate: 2026-12-24\nGuests: 3",
                values: ["guests": "3", "date": "2026-12-24"]
            ) == "Book it · 2026-12-24 · 3"
        )
        #expect(
            CardReplyPlacement.summary(
                text: "Book it on 2026-12-24",
                values: ["date": "2026-12-24", "guests": "3"]
            ) == "Book it on 2026-12-24 · 3"
        )
        #expect(CardReplyPlacement.summary(text: "Choose B", values: [:]) == "Choose B")
        #expect(CardReplyPlacement.summary(text: "   \n  ", values: ["guests": "3", "note": ""]) == "3")
        #expect(CardReplyPlacement.summary(text: "", values: [:]) == "")

        let sorted = CardReplyPlacement.sortedValues(["z": "last", "a": "first", "m": ""])
        #expect(sorted.map(\.key) == ["a", "m", "z"])
        #expect(sorted.map(\.value) == ["first", "", "last"])
    }

    // MARK: - Adjacency matching against ChatLines

    @MainActor
    @Test func attachesCardReplyDirectlyUnderItsCardIncludingAcrossDayDivider() {
        let u0 = Self.item("u0", seq: 1, role: "user", text: "Plan dinner")
        let a1 = Self.item("a1", seq: 2, role: "assistant", text: Self.cardText)
        let u2 = Self.item("u2", seq: 3, role: "user", text: Self.formReply)

        let direct: [ChatLine] = [.row(.user(u0)), .row(.assistant(a1)), .row(.user(u2))]
        #expect(CardReplyPlacement.places(in: direct)["u2"] == CardReplyPlace(attached: true, cardLineID: "a1"))

        let acrossDay: [ChatLine] = [.row(.user(u0)), .row(.assistant(a1)), .day(Date(timeIntervalSince1970: 86_400)), .row(.user(u2))]
        #expect(CardReplyPlacement.places(in: acrossDay)["u2"] == CardReplyPlace(attached: true, cardLineID: "a1"))
    }

    @MainActor
    @Test func breaksAdjacencyWhenAnotherVisibleRowComesBetweenOrCardNotLoaded() {
        let u0 = Self.item("u0", seq: 1, role: "user", text: "Plan dinner")
        let a1 = Self.item("a1", seq: 2, role: "assistant", text: Self.cardText)
        let u2 = Self.item("u2", seq: 3, role: "user", text: "Something else first")
        let a3 = Self.item("a3", seq: 4, role: "assistant", text: "Sure.")
        let u4 = Self.item("u4", seq: 5, role: "user", text: Self.formReply)

        // Older card answered later: receipt with jump target back to a1.
        let later: [ChatLine] = [.row(.user(u0)), .row(.assistant(a1)), .row(.user(u2)), .row(.assistant(a3)), .row(.user(u4))]
        #expect(CardReplyPlacement.places(in: later)["u4"] == CardReplyPlace(attached: false, cardLineID: "a1"))

        // An intervening feed row breaks adjacency while keeping the card jumpable.
        let feed = FeedItem(id: "f1", conversation: "c1", at: Date(timeIntervalSince1970: 100), kind: .notice, ref: nil, body: nil)
        let withFeed: [ChatLine] = [.row(.assistant(a1)), .feed(feed), .row(.user(u4))]
        #expect(CardReplyPlacement.places(in: withFeed)["u4"] == CardReplyPlace(attached: false, cardLineID: "a1"))

        // Card page not loaded: receipt with no jump target.
        let unloaded: [ChatLine] = [.row(.user(u4))]
        let unloadedPlace = CardReplyPlacement.places(in: unloaded)["u4"]
        #expect(unloadedPlace == CardReplyPlace(attached: false, cardLineID: nil))
        #expect(unloadedPlace?.loaded == false)
    }

    @MainActor
    @Test func matchesSplitAnswerPartsCloseoutReplacedRowsAndLiveCardFeeds() throws {
        // Long assistant reply split into AnswerParts: attached to the last part, jumps to the first part's line ID.
        let longBody = Array(repeating: "Paragraph line for split answer.", count: 45).joined(separator: "\n\n")
        let parts = AnswerParts.split(longBody)
        #expect(parts.count > 1)
        let a1 = Self.item("a1", seq: 2, role: "assistant", text: longBody)
        let u2 = Self.item("u2", seq: 3, role: "user", text: Self.formReply)
        var splitLines = parts.enumerated().map { index, part in
            ChatLine.answerPart(item: a1, part: part, index: index, count: parts.count)
        }
        splitLines.append(.row(.user(u2)))
        #expect(CardReplyPlacement.places(in: splitLines)["u2"] == CardReplyPlace(attached: true, cardLineID: "a1"))

        // Closeout-replaced assistant row preserves original line ID while matching item.id.
        let replaced = ChatLine.replacing(.row(.assistant(a1)), with: .assistant(a1))
        #expect(CardReplyPlacement.places(in: [replaced, .row(.user(u2))])["u2"] == CardReplyPlace(attached: true, cardLineID: replaced.id))

        // Inline live card (`view_show`) vs pinned-to-top live card.
        let liveReply = Self.item("u3", seq: 4, role: "user", text: "Approved" + Self.actionTag(view: "view_live_1", action: "approve"))
        let inlineFeed = FeedItem(id: "fv1", conversation: "c1", at: .now, kind: .view, ref: "view_live_1", body: nil)
        #expect(
            CardReplyPlacement.places(in: [.feed(inlineFeed), .row(.user(liveReply))])["u3"]
                == CardReplyPlace(attached: true, cardLineID: "feed-fv1")
        )

        let pinnedBody: JSONValue = .object([
            "view": .object([
                "id": .string("view_live_1"),
                "conversation": .string("c1"),
                "version": .number(1),
                "view": .object(["fallback": .string("Pinned"), "sections": .array([])]),
                "created_at": .string("2026-12-07T00:00:00Z"),
                "updated_at": .string("2026-12-07T00:00:00Z"),
                "pin": .string("top"),
            ]),
        ])
        let pinnedFeed = FeedItem(id: "fv2", conversation: "c1", at: .now, kind: .view, ref: "view_live_1", body: pinnedBody)
        #expect(
            CardReplyPlacement.places(in: [.feed(pinnedFeed), .row(.user(liveReply))])["u3"]
                == CardReplyPlace(attached: false, cardLineID: nil)
        )
    }

    @MainActor
    @Test func ordinaryMessagesAndMidTextTagsProduceEmptyPlacesMap() {
        let a1 = Self.item("a1", seq: 1, role: "assistant", text: Self.cardText)
        let u2 = Self.item("u2", seq: 2, role: "user", text: "see <persona-action view=\"a1/0\" action=\"x\">{\"values\":{}}</persona-action> in the middle\nok")
        let u3 = Self.item("u3", seq: 3, role: "user", text: "Plain ordinary message")
        let places = CardReplyPlacement.places(in: [.row(.assistant(a1)), .row(.user(u2)), .row(.user(u3))])
        #expect(places.isEmpty)
    }

    // MARK: - Presentation & exclusions

    @Test func choosesAttachedOrReceiptAndKeepsAttachmentsVisibleAboveReceipt() throws {
        let parsed = try #require(AssistantActionSource.parse(Self.formReply))
        let plainRow = UserRowText(Self.formReply)

        #expect(
            CardReplyPlacement.presentation(row: plainRow, place: CardReplyPlace(attached: true, cardLineID: "a1"))
                == .attached(parsed)
        )
        #expect(
            CardReplyPlacement.presentation(row: plainRow, place: CardReplyPlace(attached: false, cardLineID: "a1"))
                == .receipt(parsed, cardLineID: "a1")
        )
        #expect(
            CardReplyPlacement.presentation(row: plainRow, place: nil)
                == .receipt(parsed, cardLineID: nil)
        )

        // Photo attachment forces receipt even when adjacent so the photo remains visible above it.
        let withPhoto = UserRowText("Book it\n<attached_images>/tmp/photo.jpg</attached_images>" + Self.actionTag(view: "a1/0", action: "submit"))
        let photoParsed = try #require(withPhoto.cardSource)
        #expect(!withPhoto.images.isEmpty)
        #expect(
            CardReplyPlacement.presentation(row: withPhoto, place: CardReplyPlace(attached: true, cardLineID: "a1"))
                == .receipt(photoParsed, cardLineID: "a1")
        )

        // Context block (non-quote, non-forward) forces receipt so the context group stays visible above it.
        let contextXML = ContextRef(kind: "context", title: "Spec", url: "https://example.com/spec", text: "Body").xml
        let withContext = UserRowText(contextXML + "\n\nBook it" + Self.actionTag(view: "a1/0", action: "submit"))
        let contextParsed = try #require(withContext.cardSource)
        #expect(!withContext.refs.isEmpty)
        #expect(
            CardReplyPlacement.presentation(row: withContext, place: CardReplyPlace(attached: true, cardLineID: "a1"))
                == .receipt(contextParsed, cardLineID: "a1")
        )
    }

    @Test func preservesFullBubbleForOutboxEditingQuotingForwardingExternalAndOrdinaryMessages() {
        let adjacent = CardReplyPlace(attached: true, cardLineID: "a1")
        let cardRow = UserRowText(Self.formReply)

        // Outbox (sending / failed / waiting to retry), in-place editing, and external/channel source keep bubble.
        #expect(CardReplyPlacement.presentation(row: cardRow, place: adjacent, isOutbox: true) == .bubble)
        #expect(CardReplyPlacement.presentation(row: cardRow, place: adjacent, isEditing: true) == .bubble)
        #expect(CardReplyPlacement.presentation(row: cardRow, place: adjacent, hasExternalSource: true) == .bubble)

        // Quoted message (XML quote ref or leading `> ` quote block) keeps bubble.
        let quoteRef = ContextRef.quote("Earlier line", from: "Persona", msg: "a0").xml
        let quotedXMLRow = UserRowText(quoteRef + "\n\nBook it" + Self.actionTag(view: "a1/0", action: "submit"))
        #expect(CardReplyPlacement.presentation(row: quotedXMLRow, place: adjacent) == .bubble)

        let quotedMarkdownRow = UserRowText("> Quoted excerpt\n\nBook it" + Self.actionTag(view: "a1/0", action: "submit"))
        #expect(CardReplyPlacement.presentation(row: quotedMarkdownRow, place: adjacent) == .bubble)

        // Forwarded message keeps bubble.
        let forwardRef = ContextRef(kind: ForwardMessage.kind, title: "Persona", url: "", text: "Forwarded body").xml
        let forwardRow = UserRowText(forwardRef + "\n\nBook it" + Self.actionTag(view: "a1/0", action: "submit"))
        #expect(CardReplyPlacement.presentation(row: forwardRow, place: adjacent) == .bubble)

        // Ordinary message keeps bubble even if a place entry existed.
        let ordinaryRow = UserRowText("Just a normal message")
        #expect(CardReplyPlacement.presentation(row: ordinaryRow, place: adjacent) == .bubble)
    }

    // MARK: - Expand / collapse disclosure state

    @Test func expandAndCollapseStateTogglesCleanly() {
        var state = CardReplyDisclosureState()
        #expect(!state.isExpanded)

        state.toggle()
        #expect(state.isExpanded)

        state.toggle()
        #expect(!state.isExpanded)

        state.toggle()
        state.collapse()
        #expect(!state.isExpanded)
    }
}
