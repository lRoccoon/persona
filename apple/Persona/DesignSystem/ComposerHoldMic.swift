#if os(iOS)
import BeautifulUI
import SwiftUI

/// What a held mic is doing, shared by the mic (which takes the finger) and the composer's box (which draws the hold's
/// strip, wave and mic over itself, `ComposerHoldOverlay`). The mic is the composer's one voice entry (#27743).
@MainActor @Observable
final class ComposerHold {
    /// The finger is holding the mic and dictation is on; what is heard waits here, not in the draft.
    private(set) var holding = false
    /// Where the finger is from where it went down.
    var translation: CGSize = .zero
    private(set) var heard = ""
    /// The finger let go and the hub's last words are on their way (`DictationStarting.finishesOnHub`): the card stays
    /// with "Transcribing…" until they come (at most `HubDictationSession.finalWait`), then they go into the draft.
    private(set) var transcribing = false
    private(set) var since: Date = .distantPast
    /// The mic's frame in the box (`ComposerHold.space`); zero while no mic is on screen.
    var micFrame: CGRect = .zero
    /// The draft when the hold began; what is heard goes after it.
    @ObservationIgnored private var draft = ""
    @ObservationIgnored private var run: UUID?

    static let space = "composer-hold"

    /// The finger has held long enough: dictation starts, what it hears kept aside until the finger decides. `hints`
    /// tell it the language spoken (`Dictation.start`), after the draft.
    /// Returns false when no hold began (a live call, or one already running).
    @discardableResult
    func begin(_ dictation: any DictationStarting, text: Binding<String>, hints: [String] = [], reduceMotion: Bool) -> Bool {
        // The last hold's words are still coming: a new one would take the microphone from under them.
        guard !holding, !transcribing else { return false }
        // A live system call: a note, and no hold begins (dictation would cut the call's microphone).
        if let refusal = dictation.callRefusal {
            AppModel.shared.toast = Toast(refusal)
            return false
        }
        draft = text.wrappedValue
        heard = ""
        translation = .zero
        since = .now
        let mine = UUID()
        run = mine
        Haptics.tap()
        withAnimation(reduceMotion ? nil : Theme.Motion.holdAppear) { holding = true }
        // A finger let go while the microphone is still asked for has stopped dictation (`finish`), which ends this
        // start before it listens; it also takes over from a tap's start that is waiting or already listening (#3407).
        dictation.start(hints: [draft] + hints, update: { [weak self] words in
            guard let self, self.run == mine else { return }
            self.heard = words
        }, failed: { [weak self] problem in
            AppModel.shared.toast = Toast(problem, style: .error)
            if let self, self.run == mine { self.end(reduceMotion: reduceMotion) }
        })
        return true
    }

    func finish(_ outcome: DictationHold.Outcome, _ dictation: any DictationStarting, text: Binding<String>, reduceMotion: Bool) {
        guard holding else { return }
        if outcome == .keep, dictation.finishesOnHub {
            // The hub's words for what was said last come after the stop: the card says so meanwhile, and its words
            // keep following the hub's (`begin`'s update, still this run's). Whatever the hub does, `finish` comes
            // back within its wait with the best words heard, the device's when the hub has none.
            let mine = run
            withAnimation(reduceMotion ? nil : Theme.Motion.state) { transcribing = true }
            end(reduceMotion: reduceMotion)
            Task {
                let words = await dictation.finish(settling: false)
                guard run == mine else { return }
                // Typed meanwhile, or not: the words go after the draft as it is now.
                text.wrappedValue = DictationHold.joined(text.wrappedValue, words)
                run = UUID()
                withAnimation(reduceMotion ? nil : Theme.Motion.holdLeave) { transcribing = false }
            }
            return
        }
        dictation.stop(settling: false)
        if outcome == .keep { text.wrappedValue = DictationHold.joined(draft, heard) }
        run = UUID()
        end(reduceMotion: reduceMotion)
    }

    /// Something else takes the draft while the finger is still down (the page editor opening, #27743): the hold ends
    /// now, what was heard kept after the draft, and the finger's later lift finds nothing to finish.
    func close(_ dictation: any DictationStarting, text: Binding<String>, reduceMotion: Bool) {
        finish(.keep, dictation, text: text, reduceMotion: reduceMotion)
    }

    #if DEBUG
    /// `-showDictationHold <points>` (screenshots): the hold as it looks a few seconds in, with the sample's words
    /// (`-showDictationSample`) heard and the finger that far left. Nothing listens.
    func showSample(heard words: String, left: CGFloat) {
        heard = words
        translation = CGSize(width: -left, height: 0)
        since = Date.now.addingTimeInterval(-4)
        holding = true
    }
    #endif

    private func end(reduceMotion: Bool) {
        withAnimation(reduceMotion ? nil : Theme.Motion.holdLeave) {
            holding = false
            translation = .zero
        }
    }
}

/// The shell composer's mic on the iPhone and iPad (#9619): a tap opens the dictation bar, ■ where the mic was;
/// held, it dictates while held (`DictationHold`, `MicPress`), Telegram's voice button without its lock.
struct ComposerHoldMic: View {
    let dictation: Dictation
    @Binding var text: String
    let hold: ComposerHold
    var id: String
    /// What tells dictation the language spoken besides the draft: the owner's recent messages in this chat.
    var hints: () -> [String] = { [] }
    /// What a tap does; nil: dictation into the draft on or off (`Dictation.toggle`).
    var tap: (() -> Void)? = nil
    /// The dictation bar is over it and shows the listening itself: the mic under it does not pulse (a hidden pulse still
    /// stepped the window's animations every frame).
    var quiet = false
    var idleSymbol = Theme.Icon.dictate
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        ComposerMicFace(listening: dictation.isListening && !hold.holding && !hold.transcribing && !quiet, idleSymbol: idleSymbol)
            // The mic gone under the finger (the page went away, or the box closed to a line of voice and stop), or the
            // touch taken away (a call, a system alert): what was heard goes into the draft (`MicPress`).
            .modifier(MicPress(holds: !dictation.isListening, tap: tapped,
                               began: { hold.begin(dictation, text: $text, hints: hints(), reduceMotion: reduceMotion) },
                               moved: { hold.translation = $0 },
                               ended: { hold.finish($0, dictation, text: $text, reduceMotion: reduceMotion) }))
            .onGeometryChange(for: CGRect.self) { $0.frame(in: .named(ComposerHold.space)) } action: { hold.micFrame = $0 }
            .onDisappear { hold.micFrame = .zero }
            .micAccessibility(listening: dictation.isListening, id: id, tap: tapped)
            .shellScaled()
            #if DEBUG
            .task {
                guard let shown = UserDefaults.standard.string(forKey: "showDictationHold"), let left = Double(shown) else { return }
                try? await Task.sleep(for: .seconds(1)) // once the composer has settled
                hold.showSample(heard: UserDefaults.standard.string(forKey: "showDictationSample") ?? "", left: left)
            }
            #endif
    }

    private func tapped() {
        if let tap { tap() } else { dictation.toggle(into: $text, hints: hints) }
    }
}

/// The held transcript's top edge fades over `Theme.Size.fadeEdge` once older lines have scrolled up past it (#27743),
/// so a line cut there reads as "more above"; words that fit are drawn as they are, with no mask at all.
private struct TranscriptTopFade: ViewModifier {
    @State private var scrolled = false
    @State private var height: CGFloat = 0

    func body(content: Content) -> some View {
        content
            .onScrollGeometryChange(for: [CGFloat].self) { g in
                [g.contentOffset.y + g.contentInsets.top, g.containerSize.height]
            } action: { _, now in
                scrolled = now[0] > 1
                height = now[1]
            }
            .mask {
                if scrolled, height > 0 {
                    let f = min(Theme.Size.fadeEdge / height, 0.4)
                    LinearGradient(stops: [.init(color: .clear, location: 0), .init(color: .black, location: f),
                                           .init(color: .black, location: 1)],
                                   startPoint: .top, endPoint: .bottom)
                } else {
                    Rectangle()
                }
            }
    }
}

/// Over the box while the mic is held (#26755): a card the box's width with what is heard so far, wrapped over as many
/// lines as it takes (scrolling at the newest line past `Theme.Hold.transcriptMaxHeight`), above one calm row of the recording
/// dot, the time, the voice's wave and "Slide to cancel" level with the mic. The mic stays in its own slot as the same thin
/// glyph, tinted while held (no circle grows around it, #27743); the card grows upward when the words need more room.
struct ComposerHoldOverlay: View {
    let hold: ComposerHold
    let meter: DictationMeter
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    /// The most the words take before they scroll, following the text size.
    @ScaledMetric(relativeTo: .body) private var transcriptMax = Theme.Hold.transcriptMaxHeight

    var body: some View {
        GeometryReader { box in
            // Each part comes and goes with its own transition: one around them all would hide theirs.
            ZStack(alignment: .topLeading) {
                if hold.holding || hold.transcribing {
                    card(box.size)
                        .frame(width: box.size.width, height: box.size.height, alignment: .bottom)
                        .transition(.opacity)
                }
                // No mic on screen (it went with the box mid-hold): the card alone.
                if hold.holding, hold.micFrame != .zero { mic }
            }
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }


    /// The mic's slot at the trailing end, kept clear of everything the card draws.
    private func micSlot(_ size: CGSize) -> CGFloat {
        hold.micFrame == .zero ? Theme.Space.l : max(Theme.Space.l, size.width - hold.micFrame.minX + Theme.Space.s)
    }

    private func card(_ size: CGSize) -> some View {
        let mic = hold.micFrame
        // The status row sits level with the mic; without one, it is centred in the box's last line.
        let rowHeight = mic == .zero ? size.height : mic.height
        let below = mic == .zero ? 0 : max(0, size.height - mic.maxY)
        return VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            if !hold.heard.isEmpty {
                transcript
                    .padding(.top, Theme.Space.s)
                    .padding(.trailing, Theme.Space.l)
                    .transition(.opacity)
            }
            statusRow
                .frame(height: rowHeight)
                .padding(.trailing, micSlot(size))
                .padding(.bottom, below)
        }
        .padding(.leading, Theme.Space.l)
        .frame(width: size.width)
        .frame(minHeight: size.height, alignment: .bottom)
        // Its own height, not the box's: the card's surface has to reach over every line of the words.
        .fixedSize(horizontal: false, vertical: true)
        // The composer's own surface, its edge and shadow included: the card reads as the box grown upward.
        .modifier(ComposerSurface())
        .animation(reduceMotion ? nil : Theme.Motion.state, value: hold.heard.isEmpty)
    }

    /// Every word, wrapped across the card's width; past `transcriptMax` it scrolls, held at the newest line, instead
    /// of being cut off. Under the card's fixed size the scroll view takes its words' height, up to that.
    private var transcript: some View {
        ScrollView(.vertical) {
            Text(verbatim: hold.heard)
                .font(Theme.Font.body)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .scrollIndicators(.hidden)
        .scrollBounceBehavior(.basedOnSize)
        .defaultScrollAnchor(.bottom)
        .modifier(TranscriptTopFade())
        .frame(maxHeight: transcriptMax)
    }

    @ViewBuilder private var statusRow: some View {
        if hold.transcribing {
            // Let go: the hub's last words are coming. The wave and the slide are gone; nothing can be dropped now.
            HStack(spacing: Theme.Space.s) {
                ProgressView()
                    .controlSize(.small)
                Text("Transcribing…")
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                Spacer(minLength: 0)
            }
            .transition(.opacity)
        } else {
            listeningRow
        }
    }

    private var listeningRow: some View {
        HStack(spacing: Theme.Space.s) {
            RecordingDot(blinks: !reduceMotion)
            Text(timerInterval: hold.since...Date.distantFuture, countsDown: false)
                .font(Theme.Font.secondary.monospacedDigit())
                .foregroundStyle(.secondary)
                .fixedSize()
            DictationWaveView(meter: meter, listening: hold.holding, id: "composer-hold-wave")
                .frame(maxWidth: .infinity)
            slideLabel
                .fixedSize()
        }
        .clipped() // the label slides away under the wave
    }

    /// Telegram's: it follows the finger at half its pace and fades over the last points before the drop.
    private var slideLabel: some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(Theme.Icon.slideToCancel)
            Text("Slide to cancel").lineLimit(1)
        }
        .font(Theme.Font.secondary)
        .foregroundStyle(.secondary)
        .offset(x: -DictationHold.labelShift(hold.translation))
        .opacity(DictationHold.labelOpacity(hold.translation))
    }

    /// The mic where it is, the idle face's size and weight, tinted while held: no filled circle grows over the row.
    private var mic: some View {
        let frame = hold.micFrame
        return ThemedIcon(Theme.Icon.dictating)
            .font(Theme.Font.heading)
            .fontWeight(.medium)
            .foregroundStyle(Theme.accent)
            .frame(width: frame.width, height: frame.height)
            .position(x: frame.midX, y: frame.midY)
            .transition(.opacity)
    }
}

/// The red dot of a recording: it blinks on a one-second beat (Telegram's), or stays lit with Reduce Motion.
private struct RecordingDot: View {
    var blinks: Bool
    @State private var dim = false

    var body: some View {
        Circle()
            .fill(Theme.danger)
            .scaledFrame(width: Theme.Size.dotXL, height: Theme.Size.dotXL)
            .opacity(dim ? 0 : 1)
            .onAppear {
                guard blinks else { return }
                withAnimation(Theme.Motion.holdBlink.repeatForever(autoreverses: true)) { dim = true }
            }
    }
}
#endif
