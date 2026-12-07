import MarkdownUI
import PersonaKit
import SwiftUI

// A reply's translation on screen (#20662; docs/apple/ios.md「Translation」, the web's views/chat/ReplyTranslationView.tsx):
//
// - Translate in the footer under a finished exchange's last reply (`ReplyUsageFooter`): Stop while it runs, the original
//   again once it shows; the menu beside it switches how it shows (`ReplyTranslationMode`), for this reply and as the
//   default for the next.
// - Original and Translation: the reply as it always draws, with each block's translation under it in the quieter ink
//   and a step smaller, no rule beside it (table cells too). The reply's Markdown is drawn with a mark at the end of
//   every block (`ReplyTranslationText.slot`) and the theme `personaBilingual`, whose blocks draw the slot their mark
//   names (`ReplyTranslationSlotBlock`). The original is parsed once; a streamed piece redraws one slot. A block still
//   to come shows a quiet bar while the translation runs.
// - Translation Only: the reply's own Markdown with each block's words replaced, growing as a streamed reply does.

extension EnvironmentValues {
    /// The translation the reply's Markdown below draws under its blocks (Original and Translation).
    @Entry var replyTranslationEntry: ReplyTranslationEntry? = nil
    /// The replies whose footer offers Translate: each finished exchange's last one (`ReplyUsageLoader`).
    @Entry var replyAnswers: Set<String> = []
    /// The chat's hub group, which its replies are translated on; nil outside a chat (no Translate).
    @Entry var replyTranslationGroup: String? = nil
}

// MARK: - The reply's words

/// A reply's words (all of them, or one part of a long one), or its translation while one shows.
struct ReplyTranslationSwitch<Shown: View, Original: View>: View {
    let row: ReplyTranslationRow
    let text: String
    @ViewBuilder let shown: (ReplyTranslationEntry) -> Shown
    @ViewBuilder let original: () -> Original

    var body: some View {
        if let entry = row.shown(for: text) {
            shown(entry).replyTranslationAttached(entry)
        } else {
            original()
        }
    }
}

/// What a reply shows while its translation does: under its blocks, or in their place. `part`: one part of a long
/// answer drawn in parts (the original's parts and this one's index), cut where the original is cut.
struct ReplyTranslationWords: View {
    let entry: ReplyTranslationEntry
    let itemID: String
    let memoKey: String
    var part: (parts: [AnswerParts.Part], index: Int)? = nil

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ReplyTranslationWords")
        #endif
        if entry.inPlace {
            ReplyTranslationInPlace(entry: entry, itemID: itemID, memoKey: memoKey, part: part)
        } else {
            bilingual
        }
    }

    /// The reply with each block's mark, drawn by the bilingual theme: the same text for as long as the translation
    /// shows, so its Markdown is parsed once (`RowMemo`).
    @ViewBuilder private var bilingual: some View {
        let key = memoKey + "\u{2}tr\u{2}" + entry.target
        let pieces = entry.bilingualPieces()
        if let part {
            let text = ReplyTranslationText.part(pieces, of: part.parts, index: part.index, original: originalPieces)
            let memo = RowMemo.assistant(key) { _ in AssistantRowText(text) }
            LinkedMarkdown(plain: memo.markdown, paths: memo.paths, key: key)
                .markdownTheme(.personaBilingual)
                .environment(\.replyTranslationEntry, entry)
        } else {
            let text = ReplyTranslationText.joined(pieces)
            let memo = RowMemo.assistant(key) { _ in AssistantRowText(text) }
            AssistantRichMarkdown(text: text, itemID: itemID, memo: memo, memoKey: key)
                .markdownTheme(.personaBilingual)
                .environment(\.replyTranslationEntry, entry)
        }
    }

    private var originalPieces: [ReplyTranslationText.Piece] {
        ReplyTranslationText.pieces(entry.blocks ?? [], suffix: entry.suffix) { .text($0.source) }
    }
}

/// Translation Only (or an older hub's whole translation): the reply's Markdown with the translated words, drawn as
/// the reply is. While it streams it redraws with each piece, as a streamed reply does.
private struct ReplyTranslationInPlace: View {
    let entry: ReplyTranslationEntry
    let itemID: String
    let memoKey: String
    var part: (parts: [AnswerParts.Part], index: Int)?

    var body: some View {
        let pieces = entry.translatedPieces()
        let text: String = if let part, entry.whole == nil {
            ReplyTranslationText.part(pieces, of: part.parts, index: part.index,
                                      original: ReplyTranslationText.pieces(entry.blocks ?? [], suffix: entry.suffix) { .text($0.source) })
        } else if part?.index ?? 0 > 0 {
            "" // an older hub's whole translation shows in the first part
        } else {
            ReplyTranslationText.joined(pieces)
        }
        if !text.isEmpty {
            // Keyed by the words: a piece more is another text to link.
            let key = memoKey + "\u{2}in\u{2}" + entry.target + "\u{2}" + String(text.hashValue)
            AssistantRichMarkdown(text: text, itemID: itemID, memo: AssistantRowText(text), memoKey: key)
                .markdownTheme(.persona)
        }
    }
}

// MARK: - Under each block

extension MarkdownUI.Theme {
    /// The reply's theme with each block's translation under it (Original and Translation): a paragraph (a list item's
    /// or a quote's too), a heading or a table cell whose Markdown ends with a translation's mark draws that block's
    /// translation under itself.
    @MainActor static var personaBilingual: MarkdownUI.Theme { bilingualAtScale.value }
    @MainActor private static let bilingualAtScale = PerTextScale { makeBilingual() }

    @MainActor private static func makeBilingual() -> MarkdownUI.Theme {
        persona
            .paragraph { config in ReplyTranslationSlotBlock(content: config.content) { personaParagraph(config) } }
            .heading1 { config in ReplyTranslationSlotBlock(content: config.content, heading: true) { personaHeading1(config) } }
            .heading2 { config in ReplyTranslationSlotBlock(content: config.content, heading: true) { personaHeading2(config) } }
            .heading3 { config in ReplyTranslationSlotBlock(content: config.content, heading: true) { personaHeading3(config) } }
            .heading4 { config in ReplyTranslationSlotBlock(content: config.content, heading: true) { minorHeading(config) } }
            .heading5 { config in ReplyTranslationSlotBlock(content: config.content, heading: true) { minorHeading(config) } }
            .heading6 { config in ReplyTranslationSlotBlock(content: config.content, heading: true) { minorHeading(config) } }
            .tableCell { config in FittedTableCell(config: config, translated: true).runFonts() }
    }

    /// A block's translation: the reply's inline Markdown a step smaller, in the quieter ink, with no space of its own
    /// around it (it sits in its block's).
    @MainActor static var personaTranslation: MarkdownUI.Theme { translationAtScale.value }
    @MainActor private static let translationAtScale = PerTextScale { makeTranslation(heading: false) }
    /// Under a heading: a little heavier, as the heading is.
    @MainActor static var personaTranslationHeading: MarkdownUI.Theme { translationHeadingAtScale.value }
    @MainActor private static let translationHeadingAtScale = PerTextScale { makeTranslation(heading: true) }
    /// In a table cell: a step smaller than the cell's words (`FittedTableCell`'s `ReplyMetrics.table`).
    @MainActor static var personaTranslationCell: MarkdownUI.Theme { translationCellAtScale.value }
    @MainActor private static let translationCellAtScale = PerTextScale {
        makeTranslation(heading: false, size: ReplyMetrics.table * Theme.Reply.translationSize)
    }

    /// size: em of the reply's words. It goes on the paragraph: this `Markdown`'s root sets its size in points after its
    /// theme's text style (the size it finds there, scaled with the text size), so an em in `text`, or one set around
    /// this view, was lost and the translation drew as large as the reply; given the reply's already scaled size, it was
    /// scaled twice. Its text style starts from the reply's size unscaled, as `persona`'s does (#21598).
    @MainActor private static func makeTranslation(heading: Bool, size: CGFloat = Theme.Reply.translationSize) -> MarkdownUI.Theme {
        persona
            .text {
                FontSize(Theme.Level.body.size * Theme.Font.scale)
                ForegroundColor(Theme.Reply.secondaryInk)
                if heading { FontWeight(.medium) }
            }
            .paragraph { config in
                config.label.runFonts().fixedSize(horizontal: false, vertical: true).relativeLineSpacing(.em(ReplyMetrics.lineSpacing))
                    .markdownTextStyle { FontSize(.em(size)) } // around the line spacing too, which is in its em
            }
    }
}

/// A block of the reply in Original and Translation: the block, and under it the translation its mark names.
struct ReplyTranslationSlotBlock<Block: View>: View {
    @Environment(\.replyTranslationEntry) private var entry
    let content: MarkdownContent
    var heading = false
    @ViewBuilder let block: () -> Block

    var body: some View {
        if let entry, let id = ReplyTranslationText.slotID(in: content.renderMarkdown()) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                block()
                ReplyTranslationSlotView(entry: entry, id: id, heading: heading)
            }
        } else {
            block()
        }
    }
}

/// One block's translation, under it: what came so far while it streams, a quiet bar while it is still to come,
/// nothing for a block that keeps its source (or one that never came).
struct ReplyTranslationSlotView: View {
    let entry: ReplyTranslationEntry
    let id: String
    var heading = false
    /// A table cell's (`personaTranslationCell`).
    var cell = false
    /// A table cell's: its words' alignment.
    var alignment: HorizontalAlignment = .leading

    var body: some View {
        let state = entry.slot(id).state
        if state.kept || (state.text.isEmpty && !entry.running) {
            EmptyView()
        } else if state.text.isEmpty {
            ReplyTranslationPlaceholder()
        } else {
            Markdown(SingleTildeEscape.apply(state.text))
                .markdownTheme(cell ? .personaTranslationCell : heading ? .personaTranslationHeading : .personaTranslation)
                .markdownSoftBreakMode(.lineBreak)
                .accessibilityIdentifier("chat.translation.slot")
        }
    }
}

/// Where a block's translation is still to come: a quiet bar, as wide as a short line.
struct ReplyTranslationPlaceholder: View {
    var body: some View {
        Capsule()
            .fill(Theme.Fill.chip)
            .scaledFrame(maxWidth: Theme.Reply.translationBarWidth, minHeight: Theme.Reply.translationBarHeight,
                         maxHeight: Theme.Reply.translationBarHeight, alignment: .leading)
            .padding(.vertical, Theme.Space.xs)
            .accessibilityHidden(true)
            .accessibilityIdentifier("chat.translation.waiting")
    }
}

// MARK: - The footer's control

/// Translate under a reply, and the menu beside it while a translation shows (`ReplyUsageFooter`).
struct ReplyTranslationControl: View {
    let row: ReplyTranslationRow
    let text: String
    let group: String

    var body: some View {
        let entry = row.entry.flatMap { $0.target == ReplyTranslations.target && $0.text == text ? $0 : nil }
        let running = entry?.running == true && entry?.shown == true
        let on = entry?.visible == true && !running
        HStack(spacing: Theme.Space.flush) {
            Button {
                Haptics.tap()
                ReplyTranslations.shared.toggle(row: row.key, text: text, group: group)
            } label: {
                ThemedIcon(running ? Theme.Icon.stopTranslating : Theme.Icon.translate)
                    .foregroundStyle(on ? AnyShapeStyle(Theme.accent) : AnyShapeStyle(Theme.Reply.secondaryInk))
                    .scaledFrame(width: Theme.Size.wellS, height: Theme.Size.wellS)
                    .background(running ? Theme.Fill.chip : .clear, in: .circle)
                    .frame(minHeight: Theme.Size.tapTarget)
                    .contentShape(TranslateTouchArea())
            }
            .buttonStyle(.plain)
            .accessibilityLabel(running ? String(localized: "Stop Translating [Reply]")
                                : on ? String(localized: "Show Original") : String(localized: "Translate [Reply]"))
            .accessibilityIdentifier("chat.translate")
            if let entry, entry.visible, entry.switchable {
                ReplyTranslationModeMenu(entry: entry)
            }
        }
        .modifier(OptionalAttach(entry: entry))
        #if DEBUG
        .onAppear { ReplyTranslations.shared.showForScreenshots(row: row.key, text: text, group: group) }
        #endif
    }
}

/// The translate button's touch area: a finger's worth (`Theme.Size.tapTarget`) from the icon's top down, and a little
/// to each side, never up over the words above it (#24011). Its row is as tall as a touch target with the icon in the
/// middle, so a plain `.rect` reached about a half-icon above the icon, into the reply's last line, where a long press
/// lifts the message: the press hit this button instead and nothing came up.
private struct TranslateTouchArea: Shape {
    nonisolated func path(in rect: CGRect) -> Path {
        let top = max(rect.minY, rect.midY - Theme.Size.wellS / 2)
        return Path(CGRect(x: rect.minX - Theme.Space.s, y: top,
                           width: rect.width + 2 * Theme.Space.s,
                           height: max(Theme.Size.tapTarget, rect.maxY - top)))
    }
}

/// The way a translation shows, for this reply; the next translations start the same way.
private struct ReplyTranslationModeMenu: View {
    let entry: ReplyTranslationEntry

    var body: some View {
        let title = String(localized: "Show Translation As")
        Menu {
            Picker(title, selection: Binding(get: { entry.mode }, set: { mode in
                entry.setDisplayMode(mode)
                TranslationPrefs.replyMode = mode
            })) {
                ForEach(ReplyTranslationMode.allCases, id: \.self) { Text($0.title).tag($0) }
            }
        } label: {
            ThemedIcon(Theme.Icon.translationDisplay)
                .foregroundStyle(Theme.accent)
                .scaledFrame(width: Theme.Size.iconS, height: Theme.Size.wellS)
                .frame(minHeight: Theme.Size.tapTarget)
                .contentShape(TranslateTouchArea())
        }
        .menuOrder(.fixed)
        .accessibilityLabel(title)
        .accessibilityValue(entry.mode.title)
        .accessibilityIdentifier("chat.translation.mode")
    }
}

/// Under a reply while its translation has something to say: the hub's words while its model is busy, why it
/// failed, or that there was nothing to translate.
struct ReplyTranslationStatus: View {
    let row: ReplyTranslationRow
    let text: String

    var body: some View {
        if let entry = row.entry, entry.target == ReplyTranslations.target, entry.text == text, entry.shown {
            if let error = entry.error, entry.phase == .failed {
                Text(error).foregroundStyle(Theme.danger).modifier(StatusLine())
            } else if let notice = entry.notice {
                Text(notice).foregroundStyle(Theme.Reply.secondaryInk).modifier(StatusLine())
            } else if entry.nothingToTranslate {
                Text("This reply is already in your language.").foregroundStyle(Theme.Reply.secondaryInk).modifier(StatusLine())
            }
        }
    }

    private struct StatusLine: ViewModifier {
        func body(content: Content) -> some View {
            content.font(Theme.Font.caption).fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityIdentifier("chat.translation.status")
        }
    }
}

// MARK: - Keeping it running

extension View {
    /// This view shows `entry`: while one does, a running translation goes on; the last one going stops it.
    func replyTranslationAttached(_ entry: ReplyTranslationEntry) -> some View { modifier(OptionalAttach(entry: entry)) }
}

private struct OptionalAttach: ViewModifier {
    let entry: ReplyTranslationEntry?
    @State private var onScreen = false
    @State private var detach: (@MainActor () -> Void)?

    func body(content: Content) -> some View {
        content
            .onAppear {
                onScreen = true
                reattach()
            }
            .onDisappear {
                onScreen = false
                detach?()
                detach = nil
            }
            .onChange(of: entry.map(ObjectIdentifier.init)) { _, _ in if onScreen { reattach() } }
    }

    private func reattach() {
        detach?()
        detach = entry?.attach()
    }
}
