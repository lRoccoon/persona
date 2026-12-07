import PersonaKit
import SwiftUI

/// `\.jumpToCardLine`, one object for the chat's life, as `FileOpener` (`#10303`).
@MainActor final class CardReplyJumper {
    let jump: (String) -> Void

    init(_ jump: @escaping (String) -> Void) {
        self.jump = jump
    }

    func callAsFunction(_ lineID: String) { jump(lineID) }
}

extension EnvironmentValues {
    /// Scrolls the chat to the line holding the card a receipt answered (set by `ChatView`).
    @Entry var jumpToCardLine: CardReplyJumper? = nil
}

/// A message sent from an assistant card, drawn without a full user bubble (`card-reply-plan-b`,
/// `docs/assistant/assistant-views.md` "Card replies in the chat"):
/// - Right under its card (`attached == true`): one quiet line, "Chosen · Show full text".
/// - Anywhere else (`attached == false`): a right-aligned one-line receipt, "Answered on a card · <summary>",
///   with an upward arrow to scroll back to the card when it is loaded (`cardLineID != nil`).
/// Either opens on tap to the full reply text and submitted form `values`, and closes on a second tap.
struct CardReplyNote: View {
    var id: String
    var text: String
    var source: AssistantActionSource.Parsed
    var pathRefs: [PathRef] = []
    var attached: Bool
    var cardLineID: String?

    @State private var disclosure = CardReplyDisclosureState()
    @State private var unfold = Unfolding()
    @Environment(\.chatPin) private var pin
    @Environment(\.jumpToCardLine) private var jumpToCardLine

    private var pinKey: String { "card-reply-\(id)" }

    private var summary: String {
        CardReplyPlacement.summary(text: text, values: source.values)
    }

    private var sortedValues: [(key: String, value: String)] {
        CardReplyPlacement.sortedValues(source.values)
    }

    private func toggleExpanded() {
        Haptics.tap()
        toggleInPlace(pin, pinKey, animation: Theme.Motion.state, unfold: $unfold, closing: disclosure.isExpanded) {
            disclosure.toggle()
        }
    }

    var body: some View {
        VStack(alignment: attached ? .leading : .trailing, spacing: Theme.Space.xs) {
            if attached {
                attachedLine
            } else {
                receiptRow
            }
            if disclosure.isExpanded {
                detailPanel
            }
        }
        .frame(maxWidth: .infinity, alignment: attached ? .leading : .trailing)
        .padding(.top, attached ? -Theme.Space.s : Theme.Space.flush)
        .chatPinned(pinKey)
    }

    private var attachedLine: some View {
        Button(action: toggleExpanded) {
            HStack(spacing: Theme.Space.xs) {
                ThemedIcon(Theme.Icon.done)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.accent)
                    .accessibilityHidden(true)
                Text(disclosure.isExpanded
                    ? String(localized: "Chosen · Hide [Card Reply]")
                    : String(localized: "Chosen · Show full text [Card Reply]"))
                    .lineLimit(1)
                DisclosureChevron(open: disclosure.isExpanded)
            }
            .font(Theme.Font.caption)
            .foregroundStyle(.secondary)
            .tapTargetOutset(.vertical)
        }
        .buttonStyle(.plain)
        .accessibilityValue(disclosure.isExpanded ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
        .accessibilityHint(summary)
        .accessibilityIdentifier("card-reply-attached")
    }

    private var receiptRow: some View {
        HStack(spacing: Theme.Space.xs) {
            Button(action: toggleExpanded) {
                HStack(spacing: Theme.Space.xs) {
                    ThemedIcon(Theme.Icon.done)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                        .accessibilityHidden(true)
                    Text("Answered on a card [Card Reply]")
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .layoutPriority(1)
                    if !summary.isEmpty {
                        Text(verbatim: "· \(summary)")
                            .foregroundStyle(.primary)
                            .lineLimit(1)
                            .truncationMode(.tail)
                            .accessibilityIdentifier("card-reply-summary")
                    }
                    DisclosureChevron(open: disclosure.isExpanded)
                        .foregroundStyle(.secondary)
                }
                .font(Theme.Font.caption)
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.sm)
                .scaledFrame(minHeight: Theme.Size.wellXS)
                .background(Theme.Fill.chip, in: .capsule)
                .overlay {
                    Capsule().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline)
                }
                .tapTargetOutset(.vertical)
            }
            .buttonStyle(.plain)
            .accessibilityValue(disclosure.isExpanded ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
            .accessibilityIdentifier("card-reply-receipt")

            if let cardLineID, let jumpToCardLine {
                Button {
                    Haptics.tap()
                    jumpToCardLine(cardLineID)
                } label: {
                    ThemedIcon(Theme.Icon.goToCard)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                        .background(Theme.Fill.well, in: .circle)
                        .overlay {
                            Circle().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline)
                        }
                        .tapTargetOutset(.all)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Go to the card [Card Reply]")
                .accessibilityIdentifier("card-reply-jump")
            }
        }
        .padding(.leading, Theme.Space.xl)
    }

    private var detailPanel: some View {
        let values = sortedValues
        let trimmedText = text.trimmingCharacters(in: .whitespacesAndNewlines)
        return VStack(alignment: .leading, spacing: Theme.Space.sm) {
            if !trimmedText.isEmpty {
                PathText(text: text, refs: pathRefs, link: Theme.accent)
                    .font(Theme.Font.secondary)
                    .lineHeight(.secondary)
                    .foregroundStyle(.primary)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
            if !values.isEmpty {
                if !trimmedText.isEmpty {
                    Divider()
                }
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(values, id: \.key) { entry in
                        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.m) {
                            Text(verbatim: entry.key)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                            Text(verbatim: entry.value.isEmpty ? "—" : entry.value)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.primary)
                                .fixedSize(horizontal: false, vertical: true)
                                .textSelection(.enabled)
                        }
                    }
                }
                .accessibilityIdentifier("card-reply-values")
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .scaledFrame(maxWidth: Theme.Size.readable, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .overlay {
            RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                .strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline)
        }
        .unfolding(unfold)
        .accessibilityIdentifier("card-reply-detail")
    }
}
