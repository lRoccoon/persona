import PersonaWire
import SwiftUI

// The progress summary (#25535, replacing the card pinned to the top of the chat, #23000): the hub marks the summary it
// keeps current with `pin: "top"` (docs/assistant/owner-utterances.md "Progress"). The app no longer draws it at the top:
// the conversation's capsule row ends with a Summary entry that opens it in a tray (`ActionTray.summary`), and the
// transcript draws it as one line that opens the same tray (`SummaryLine`). The entry's number is the card's
// `entry_count` and its "new" is the card's `needs_look`, both the hub's (the app only reads them); opening it sends the
// card action `opened` (#24076). The web's `lib/summary-card.ts`.

/// What the app reads off the summary card, and the one thing it tells the hub about it.
nonisolated enum SummaryCard {
    /// The conversation's summary: the newest card the hub pins to the top (it keeps at most one).
    static func card(_ views: [String: ExtensionAssistantView]) -> ExtensionAssistantView? {
        views.values.filter { $0.pin == .top }.max { ($0.createdAt, $0.id) < ($1.createdAt, $1.id) }
    }

    /// The summary's one number on its entry: the hub's `entry_count`; 0 from a hub without it (the entry shows none).
    /// Never a number picked out of its `counts`.
    static func count(_ card: ExtensionAssistantView?) -> Int {
        max(0, card?.view.entryCount ?? 0)
    }

    /// Whether the summary still needs the owner's look: the hub's `needs_look`, never worked out here.
    static func isNew(_ card: ExtensionAssistantView?) -> Bool {
        card?.view.needsLook == true
    }

    /// What the summary says under its title: the text of its leading section keyed `status` (its update time, "No new
    /// progress."), which the card drawn in the tray leaves out (`withoutLeadingStatus`); "" without one. The hub's words.
    static func status(_ view: ExtensionView) -> String {
        guard let s = view.sections.first, s.key == "status" else { return "" }
        for item in s.items {
            if case .text(let t) = item, !t.text.isEmpty { return t.text }
        }
        return ""
    }

    /// Where a card action goes: the card's actions route (`assistantViewAction`); tests record it instead.
    typealias Send = @MainActor (AssistantViewScope, String, ExtensionViewActionInput) async -> Void

    /// Tells the hub the owner opened the summary, so what it shows no longer needs their look on any device (#24076):
    /// the card action `opened`, only while the hub says the card is new. Nothing is recorded here (the hub sends the card
    /// again without `needs_look`); a 409 (no longer the newest card), a 400 (a hub without it) or a network failure
    /// changes nothing. Nil when nothing was sent.
    @MainActor @discardableResult
    static func opened(_ card: ExtensionAssistantView?, scope: AssistantViewScope, send: @escaping Send = SummaryCard.send) -> Task<Void, Never>? {
        guard let card, isNew(card) else { return nil }
        let input = ExtensionViewActionInput(action: "opened", clientMsgId: UUID().uuidString.lowercased())
        return Task { await send(scope, card.id, input) }
    }

    @MainActor static func send(_ scope: AssistantViewScope, _ key: String, _ input: ExtensionViewActionInput) async {
        guard let api = AppModel.shared.api(scope.group) else { return }
        _ = try? await api.assistantViewAction(conversation: scope.conversation, key: key, input: input)
    }
}

/// The progress summary in the transcript, where the hub posted it (#25535): its title, the hub's counts (each number in
/// its color over its label's quiet ink, at most four, wrapping on a narrow screen) and a dot while it still needs the
/// owner's look, one button that opens the Summary entry's tray (`TaskNavigationRouter.trayRequest`). Cards it replaced keep
/// their own drawing.
struct SummaryLine: View {
    var card: ExtensionAssistantView
    var conversation: String

    var body: some View {
        let title = card.view.title.flatMap { $0.isEmpty ? nil : $0 } ?? ActionTray.summary.title
        let counts = Array((card.view.counts ?? []).prefix(4))
        let fresh = SummaryCard.isNew(card)
        let open = String(localized: "Open “\(title)” [Summary]")
        let spoken = [open] + counts.map { "\($0.count) \($0.label)" } + (fresh ? [String(localized: "New [Summary]")] : [])
        Button {
            Haptics.tap()
            TaskNavigationRouter.shared.requestTray(.summary, conversation: conversation)
        } label: {
            HStack(spacing: Theme.Space.sm) {
                if fresh {
                    Circle().fill(Theme.accent)
                        .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                        .accessibilityIdentifier("summary-line.new")
                }
                Text(title).font(Theme.Font.secondaryStrong).foregroundStyle(.primary).lineLimit(2)
                FlowLayoutRow(spacing: Theme.Space.m) {
                    ForEach(Array(counts.enumerated()), id: \.offset) { _, c in
                        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xxs) {
                            Text(c.count, format: .number).font(Theme.Font.labelStrong.monospacedDigit()).foregroundStyle(pinnedInk(c.color))
                            Text(c.label).font(Theme.Font.label).foregroundStyle(.secondary)
                        }
                        .lineLimit(1)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.sm)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.ChatBox.persona, in: .rect(cornerRadius: Theme.Radius.card))
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(spoken.joined(separator: ", "))
        .accessibilityAddTraits(.isButton)
        .accessibilityIdentifier("summary-line")
    }
}

/// A count's or a summary section title's ink in the summary's pinned look: its named color, or the quiet ink for gray
/// and a name this app does not know. The named colors here are the darker text hues (`Theme.Hue`), which hold their
/// contrast on the tray's surface and the transcript line's gray.
func pinnedInk(_ name: String?) -> Color {
    name == "gray" ? .secondary : ExtensionUIStyle.color(name) ?? .secondary
}

extension View {
    /// In the summary's pinned look (`assistantCardPinned`, the Summary tray), a card's button as the owner chose it
    /// (#23000): a tinted capsule the card's width (its label takes the width), the accent's words on a wash of it;
    /// anywhere else the button as it is.
    func pinnedCardButton() -> some View { modifier(PinnedCardButton()) }
}

private struct PinnedCardButton: ViewModifier {
    @Environment(\.assistantCardPinned) private var pinned

    func body(content: Content) -> some View {
        if pinned {
            content
                .buttonStyle(PinnedTintedButtonStyle())
                .padding(.top, Theme.Space.xs)
        } else {
            content
        }
    }
}

/// The pinned look's tinted capsule: the accent's words (semibold) on the accent's soft ground (`Theme.accentTint`),
/// dimmed while pressed, at least a finger tall. The system's bordered style draws a gray fill here, not the tint the
/// owner chose.
private struct PinnedTintedButtonStyle: ButtonStyle {
    @Environment(\.isEnabled) private var enabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(Theme.Font.bodyStrong)
            .foregroundStyle(Theme.accent)
            .padding(.horizontal, Theme.Space.m)
            .frame(maxWidth: .infinity)
            .scaledFrame(minHeight: Theme.Size.tapTarget)
            .background(Theme.accentTint, in: Capsule())
            .contentShape(Capsule())
            .opacity((enabled ? 1 : 0.45) * (configuration.isPressed ? 0.7 : 1))
    }
}
