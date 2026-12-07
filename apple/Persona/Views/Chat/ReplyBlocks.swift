import MarkdownUI
import PersonaKit
import SwiftUI

/// A reply's fenced code block as Telegram draws it (#2984): a title bar on top with the fence's language (none when
/// it names none) and Copy, which takes the whole block; the code under it scrolls sideways when it is wide, so a
/// sideways drag on it still goes to the code.
/// In a chat, the bar of a block taller than the screen stays under the header while the block scrolls under it, and
/// leaves with the block's bottom edge (#25186, `PinnedCodeBar`): Copy is in reach wherever the block is read. The block
/// clips to its rounded corners, so the pinned bar is square across it.
struct ReplyCodeBlock: View {
    /// The block's own space: where the pinned bar finds the block's bottom edge.
    nonisolated static let space = "reply-code-block"

    var config: CodeBlockConfiguration
    @Environment(\.codeBarTop) private var top
    /// A lifted copy (`MessageLift`) shows the message without scrolling it in the chat: its bar stays put.
    @Environment(\.liftCopy) private var liftCopy

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ReplyCodeBlock")
        #endif
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: Theme.Space.s) {
                if let language = config.language?.trimmingCharacters(in: .whitespaces), !language.isEmpty {
                    Text(verbatim: language).font(Theme.Font.labelMedium).foregroundStyle(.secondary).lineLimit(1)
                }
                Spacer(minLength: Theme.Space.s)
                Button { CodeCopy.copy(config.content, said: String(localized: "Code copied")) } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.copy)
                        Text("Copy [Message Menu 63d90d]").lineLimit(1)
                    }
                    .font(Theme.Font.label)
                    .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .foregroundStyle(.secondary)
                .accessibilityLabel(String(localized: "Copy Code [Message Views fa2611]"))
                .accessibilityIdentifier("code-block-copy")
            }
            .padding(.horizontal, Theme.Space.m)
            // The bar is a label's height; Copy's 44 pt reach past its edges (nothing is clipped, it is drawn over the code).
            .padding(.vertical, -Theme.Space.sm)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.codeBar)
            .oneBlockInLift() // not the message's words: lifted, the text view over them has no lines for it (#3188)
            .modifier(PinnedCodeBar(top: liftCopy ? nil : top))
            .zIndex(1) // over the code, at rest and pinned
            ScrollView(.horizontal, showsIndicators: false) {
                config.label
                    .relativeLineSpacing(.em(0.2))
                    .markdownTextStyle { FontFamilyVariant(.monospaced); FontSize(.em(Theme.Level.code.size / Theme.Level.body.size)) }
                    // The style's font design (RootView's `fontDesign`) won over the monospaced variant: the code was
                    // drawn in the body's font.
                    .fontDesign(.monospaced)
                    .padding(Theme.Space.m)
            }
            // As tall as its lines, whatever height it is offered, as the paragraphs are (a table's cut rows, #10012).
            .fixedSize(horizontal: false, vertical: true)
            // A scroll view clips to its frame plus the safe area beside it: on the iPhone Duo's displays, whose status
            // bar runs down the side, long lines were drawn past the block and under that bar (#8212).
            .clipped()
            .background(Theme.codeBackground)
        }
        .clipShape(.rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .coordinateSpace(.named(Self.space))
    }
}

/// Where a chat's code block's title bar stays while the block scrolls under the header (#25186). The chat sets it on
/// its list (`ChatView.codeBarTop`); elsewhere there is none and the bar stays at the block's top.
enum CodeBarTop: Equatable, Sendable {
    /// Under the Agents header as it is folded now (`ChatChrome.shownHeight`, from the environment).
    case header
    /// This far under the top of the list (a header that does not fold: the assistant's bar, the side header).
    case room(CGFloat)

    /// The chat list's own frame (`ChatView.chatScroll`), which the header's room is measured from. Not the scroll
    /// view's `.scrollView` space: that one leaves out the list's content margins, which hold the open header's whole
    /// height, so a bar pinned from it sat that far below a folded header.
    nonisolated static let list = "code-bar-list"
}

extension EnvironmentValues {
    @Entry var codeBarTop: CodeBarTop? = nil
}

/// Where a reply's code block draws its title bar (the fence's language and Copy) while a block taller than the screen
/// scrolls under the chat's header (#25186): at the line under the header, until the block's bottom edge comes up to
/// the bar, from where the bar leaves with the block. The web does the same (#25133).
///
/// Every value is in the bar's own coordinates, where the bar's top, at rest, is 0: the bar draws `offset(…)` below
/// where it is laid out. Nothing here is measured into state; the chat works it out from the bar's geometry on each
/// frame it moves (`ReplyCodeBlock`), so pinning redraws nothing.
nonisolated enum CodeBarPin {
    /// How far below its place the bar is drawn.
    /// - Parameters:
    ///   - bar: the bar's height.
    ///   - blockBottom: the block's bottom edge.
    ///   - line: where what the chat shows begins: the top of the area that scrolls, under the header over it.
    static func offset(bar: CGFloat, blockBottom: CGFloat, line: CGFloat) -> CGFloat {
        let most = blockBottom - bar
        guard most > 0, line > 0 else { return 0 }
        return min(line, most)
    }
}

/// The bar drawn where `CodeBarPin` puts it: worked out from its geometry on each frame it moves (a visual effect), so
/// pinning writes no state and draws nothing again (docs/apple/performance.md P7). Converting the list's and the block's
/// bounds into the bar's own coordinates goes through the chat's flips (the list and its rows are drawn upside down and
/// back), so the line is the same on the screen either way. Only the Agents header's fold is read here: this
/// small view follows it as the finger folds the header, the bar's contents do not.
private struct PinnedCodeBar: ViewModifier {
    var top: CodeBarTop?
    @Environment(ChatChrome.self) private var chrome: ChatChrome?

    func body(content: Content) -> some View {
        if let top {
            let room = room(under: top)
            content.visualEffect { effect, geometry in
                effect.offset(y: Self.offset(geometry, room: room))
            }
        } else {
            content
        }
    }

    private func room(under top: CodeBarTop) -> CGFloat {
        switch top {
        // drawn from the page's top, the hairline above the list's (`ChatView.chatPane`)
        case .header: max(0, (chrome?.shownHeight ?? 0) - Theme.Size.line)
        case .room(let room): room
        }
    }

    nonisolated private static func offset(_ geometry: GeometryProxy, room: CGFloat) -> CGFloat {
        guard let list = geometry.bounds(of: .named(CodeBarTop.list)),
              let block = geometry.bounds(of: .named(ReplyCodeBlock.space)) else { return 0 }
        return CodeBarPin.offset(bar: geometry.size.height, blockBottom: block.maxY, line: list.minY + room)
    }
}

/// A reply's quote as Telegram draws it (#2984): the accent bar on the left of a faint accent card, a quote mark at its
/// top right. A long one is folded to a few lines, fading out: a tap on it opens it, its chevron folds it again. A
/// quote still being written is never folded (`replyStreaming`): it would fold and unfold as its words came.
/// Whether it is open and how tall its words are live outside the view (`QuoteFold`, by its message and its words), so
/// the copy a long press lifts shows it as the chat does from its first frame (#3188).
struct ReplyQuote: View {
    var config: BlockConfiguration
    @Environment(\.replyStreaming) private var streaming
    @Environment(\.replyKey) private var replyKey
    @ScaledMetric(relativeTo: .body) private var fold = Theme.Size.quoteFold
    /// The words' room on the right, clear of the quote mark and the chevron: they are drawn in the label's size, so it
    /// grows with them (at the largest text sizes a fixed room let the mark sit on the first line).
    @ScaledMetric(relativeTo: .caption) private var markRoom = Theme.Space.xl
    /// Its fold where it has no message (`replyKey`): its own.
    @State private var own = QuoteFold()
    /// Its words' height as this view measured it (it redraws when it changes); until then the fold's.
    @State private var height: CGFloat = 0

    var body: some View {
        let state = replyKey.isEmpty ? own : QuoteFold.of(replyKey, config.content.renderMarkdown())
        // Long enough to fold: more than a line past what a folded one shows.
        let folds = !streaming && (height > 0 ? height : state.height) > fold + Theme.Space.xl
        quote(state, folds: folds, folded: folds && !state.open)
    }

    private func quote(_ state: QuoteFold, folds: Bool, folded: Bool) -> some View {
        config.label
            .markdownTextStyle { ForegroundColor(.secondary) }
            .padding(.leading, Theme.Space.m)
            .padding(.trailing, markRoom)
            .padding(.vertical, Theme.Space.s)
            .onGeometryChange(for: CGFloat.self) { $0.size.height } action: {
                height = $0
                state.height = $0
            }
            .frame(maxHeight: folded ? fold : nil, alignment: .top)
            .clipped()
            .contentShape(.rect) // what is folded away takes no touches: it runs on over the rows below (#6645)
            .mask {
                if folded {
                    VStack(spacing: 0) {
                        Color.black
                        LinearGradient(colors: [.black, .clear], startPoint: .top, endPoint: .bottom).frame(height: Theme.Space.xl)
                    }
                } else {
                    Color.black
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.leading, Theme.Size.bar)
            .background(Theme.quoteBackground)
            .overlay(alignment: .leading) { Theme.accent.frame(width: Theme.Size.bar) }
            .clipShape(.rect(cornerRadius: Theme.Radius.badge, style: .continuous))
            // Its lines past the fold are laid out but hidden: no lines of the words to select (`FoldedQuotes`).
            .anchorPreference(key: FoldedQuotes.self, value: .bounds) { folded ? [$0] : [] }
            .overlay(alignment: .topTrailing) {
                ThemedIcon(Theme.Icon.quoteMark).font(Theme.Font.label).foregroundStyle(Theme.accent).padding(Theme.Space.s)
                    .accessibilityHidden(true)
            }
            .overlay {
                if folded { // the folded quote is one button: it opens
                    Button { withAnimation(Theme.Motion.layout) { state.open = true } } label: { Color.clear.contentShape(.rect) }
                        .buttonStyle(.plain)
                        .accessibilityLabel(String(localized: "Expand"))
                }
            }
            .overlay(alignment: .bottomTrailing) {
                if folds {
                    Button { withAnimation(Theme.Motion.layout) { state.open.toggle() } } label: {
                        ThemedIcon(state.open ? Theme.Icon.collapse : Theme.Icon.expand)
                            .font(Theme.Font.label)
                            .foregroundStyle(Theme.accent)
                            .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(state.open ? String(localized: "Collapse") : String(localized: "Expand"))
                    .accessibilityIdentifier("quote-fold")
                }
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("reply-quote")
    }
}

/// Copying code from a reply: a code block's Copy, a tap on inline code (`CodeCopyURL`, the chat's `openURL`).
enum CodeCopy {
    @MainActor static func copy(_ code: String, said: String) {
        var code = code
        while code.hasSuffix("\n") { code.removeLast() }
        UIPasteboard.general.string = code
        Haptics.success()
        AppModel.shared.toast = Toast(said, style: .success)
    }
}

/// A reply quote's fold (`ReplyQuote`): open or not, and its words' height as last measured. Kept by the quote's message
/// (`replyKey`, `RowMemo.key`: ids repeat across chats) and its words, so the chat's row and the copy a long press
/// lifts (drawn anew) show it the same, folded or open from the lift's first frame (#3188). MarkdownUI tells a block
/// nothing of where it is in its message: two quotes of one message with the same words open and close together.
@Observable final class QuoteFold {
    var open = false
    /// What a quote drawn anew starts from (its own measure redraws it): no view redraws when this changes.
    @ObservationIgnored var height: CGFloat = 0

    private static var all: [String: QuoteFold] = [:]

    static func of(_ message: String, _ words: String) -> QuoteFold {
        let key = message + "\u{0}" + words
        if let fold = all[key] { return fold }
        if all.count >= 2000 { all.removeAll(keepingCapacity: true) } // a long session's worth; then start over
        let fold = QuoteFold()
        all[key] = fold
        return fold
    }
}

extension EnvironmentValues {
    /// The reply under it is still being written (`StreamingText`): its quotes do not fold yet.
    @Entry var replyStreaming = false
    /// The message of the reply under it (`RowMemo.key`): what its quotes' folds are kept by (`QuoteFold`).
    @Entry var replyKey = ""
}
