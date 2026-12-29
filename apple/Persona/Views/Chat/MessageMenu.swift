import PersonaModuleAPI
import PersonaWire
import SwiftUI
import UIKit
import UIKit.UIGestureRecognizerSubclass

/// Message actions: long-press a message and it is lifted over the dimmed chat with the bar of Copy / Select Text / Quote /
/// Forward (and Edit for your own messages) next to it, as Telegram does (#603, `MessageLift`). Tapping outside closes it.
/// Forward (#3807) takes Share's place on iPhone and iPad where the chat forwards; Share as Image is in its picker.
@Observable
final class MessageMenu {
    var selected: String?
    /// The pressed message, drawn again over the dimmed chat (`MessageLiftLayer`).
    var lift: MessageLift?
    /// A pressed link's real address and its actions over the dimmed chat instead (#26211, `LinkPress.swift`).
    var link: LinkLift?
    /// Something is up over the dimmed chat: a lifted message or a pressed link.
    var raised: Bool { lift != nil || link != nil }
    /// Where the press landed, in the message row's coordinates (`MessageMenu.row`), where the bar is placed.
    var anchor: CGPoint = .zero
    /// A shortcut asks the message's existing lift to open in text selection mode.
    @ObservationIgnored var selectAfterLift: String?
    var turnUsage: ReplyUsageView?
    /// The lifted message's words selected where they are (#603, `LiftSelection.swift`): a second long press on it, or
    /// Select Text. nil: lifted with its bar.
    var inPlace: InPlaceSelect?
    /// The message being shared as a card.
    var sharing: ShareMessage?
    /// Forward (#3807): the chat makes the pressed message a forward and opens its picker (`forwarding`). nil: the bar
    /// keeps Share (the Mac, a chat that cannot forward).
    @ObservationIgnored var forward: ((MessageBarInfo) -> Void)?
    /// The message whose Forward was tapped: the chat shows the picker (`ForwardSheet`).
    var forwarding: ForwardDraft?
    /// Select Messages (#9468): the chat starts selecting with this message picked. nil: the chat does not select (the
    /// Mac); `selectable` says whether a message can be picked (an injected line or a `/loop` tick cannot).
    @ObservationIgnored var select: ((String) -> Void)?
    @ObservationIgnored var selectable: (String) -> Bool = { _ in false }
    /// Where the chat's messages come from ("app › leader"), printed on share cards (read when sharing: the
    /// session may not be loaded yet when the chat binds the menu).
    @ObservationIgnored var source: () -> String = { "" }
    /// The answering session, read when making a share card because it may arrive after the menu is bound.
    @ObservationIgnored var session: () -> Session? = { nil }
    /// The chat's transcript items, read on demand when an action fires so message rows never observe `store.items` (P5).
    @ObservationIgnored var items: () -> [Item] = { [] }
    /// Quote: the text, the message's id, whether it is the user's own, and the part quoted (nil: the whole message;
    /// `ContextRef.selectionPart`: words picked in Select Text).
    @ObservationIgnored var quote: ((String, String, Bool, String?) -> Void)?
    /// A message dragged to the left is quoted (Telegram's reply, #1058) in Agents chats and in Assistant chats
    /// outside the horizontal shell pager (#26355). Observed so visible rows update when the chat's navigation changes.
    var swipeQuotes = false
    @ObservationIgnored var edit: ((String) -> Void)?
    /// In-place edit or edit-as-new by message item id (#18238); falls back to `edit` when unset.
    @ObservationIgnored var editByID: ((String, String) -> Void)?
    /// Per-message edit & rewind eligibility (#18238); nil uses legacy bar defaults.
    @ObservationIgnored var editEligibility: (String) -> RewindEditEligibility? = { _ in nil }
    @ObservationIgnored var shortcutEligibility: ((Item) -> RewindEditEligibility?)?
    /// Whether the chat is currently showing a read-only historical branch (hides Edit / Rewind / Fork).
    @ObservationIgnored var viewingHistory: () -> Bool = { false }
    /// Branch to New Chat (#2137): a new conversation from the reply with this item id. canFork: the chat's session can.
    @ObservationIgnored var fork: ((String) -> Void)?
    @ObservationIgnored var canFork: () -> Bool = { false }
    /// Rewind to Here (#2915, #18238) on your own message: (item id, its text, what to restore). rewindBlock: nil when the chat's
    /// session never offers it, else why it is off now ("" when on).
    @ObservationIgnored var rewind: ((String, String, Rewind.Restore) -> Void)?
    @ObservationIgnored var rewindBlock: () -> String? = { nil }
    /// Optional per-item block reason for `RewindDialogs` (e.g. `before_compact` / `retired_segment` / transient).
    @ObservationIgnored var rewindItemBlock: ((String) -> String?)?
    /// What the chat's session offers once it is tapped (#6294, #18238, `Rewind.offer`): its own lines, the files too.
    @ObservationIgnored var rewindOffer: () -> Rewind.Offer = { .init() }
    /// Rewind to any point (`rewind_any_point`), whoever wrote the message: whether this one can be, or nil where the
    /// conversation does not offer it and only the rules above apply. The item is looked up by its id when it is not given.
    @ObservationIgnored var rewindsToPoint: (String, Item?) -> Bool? = { _, _ in nil }
    /// The point whose Rewind was tapped: the chat shows the confirmation (`RewindPointSheet`).
    var rewindPoint: RewindStart?
    /// The conversation Rewind takes back. nil: a sub-Agent's transcript or the read-only Background activity is on screen,
    /// whose messages are no place to rewind the conversation behind them from.
    private(set) var rewindKey: SessionKey?
    private(set) var offersRewind = true

    /// What the chat shows now. A rewind asked about for another conversation closes, and so does a message lifted there:
    /// its bar would act on this one.
    func shows(_ key: SessionKey, viewing: Subagent?, readOnly: Bool) {
        let target = viewing == nil && !readOnly ? key : nil
        if target != rewindKey { (rewindPoint, rewinding) = (nil, nil) }
        let shown = [key.group, key.machineID, key.sessionID, viewing?.id ?? ""]
        if shown != self.shown {
            stopReading() // what waited for the rest of a message was asked for in the last one
            more = nil
            close()
        }
        self.shown = shown
        (rewindKey, offersRewind) = (target, target != nil)
    }

    /// Branch, for after a sheet about `key` has gone: the chat may show another conversation by then, whose `fork` it is.
    func branching(from key: SessionKey) -> ((String) -> Void)? { rewindKey == key ? fork : nil }

    func askRewind(to id: String) { rewindPoint = rewindKey.map { RewindStart(key: $0, id: id) } }
    /// The message of yours whose Rewind was tapped: the chat asks what to restore (a dialog of the page, like `more`).
    var rewinding: RewindAsk?
    /// The reply whose ⋯ was tapped: the chat shows its menu (a dialog of the page, not of the bar, which the list's
    /// tap-to-close takes away with the same tap).
    var more: String?
    /// The press that opened the bar. Its own lift must not close it: the list's simultaneous tap-to-close gesture
    /// recognizes that lift as a tap (only presses longer than ~2 s fail it), and a held finger's small drift shows
    /// up as list scrolling.
    /// How wide the chat is (`MessageMenu.area`): the bar stays inside it, not the screen — beside a list on a wide
    /// display (iPhone Duo open) the screen is much wider than the chat.
    @ObservationIgnored var areaWidth: CGFloat = 0
    /// The chat's coordinate space, set by the chat on its panes.
    nonisolated static let area = "message-menu-area"
    /// A message row's coordinate space (`messageActionBar`): the press is reported in it, where the bar is placed, not
    /// in the pressed bubble's, which sits at the right of the row for your own messages (#501).
    static let row = "message-menu-row"
    @ObservationIgnored private var shown: [String] = []
    /// A shortcut's or a swipe's read of a cut message, with nothing lifted.
    @ObservationIgnored private var reading: Task<Void, Never>?
    /// What was tapped in a lifted message's bar before the rest of the message was read; the last tap counts.
    @ObservationIgnored private var waiting: ((MessageBarInfo) -> Void)?
    @ObservationIgnored private var pressing = false
    @ObservationIgnored private var pressEnded = Date.distantPast
    #if os(iOS)
    private(set) var copyToast: Toast?
    @ObservationIgnored private var copyToastTask: Task<Void, Never>?
    #endif

    func copy(_ text: String, asMarkdown: Bool = true, to pasteboard: UIPasteboard = .general) {
        if asMarkdown {
            RichClipboard.copyMarkdown(text, to: pasteboard)
        } else {
            pasteboard.string = text
        }
        confirmCopy()
    }

    func copySelection(_ selection: NSAttributedString, to pasteboard: UIPasteboard = .general) {
        RichClipboard.copy(ReplyText.copyText(selection), formatted: ReplyText.richCopy(selection), to: pasteboard)
        confirmCopy()
    }

    private func confirmCopy() {
        stopReading()
        Haptics.success()
        #if os(iOS)
        say(Toast(String(localized: "Copied to clipboard"), style: .success, duration: .milliseconds(1_200)))
        #endif
    }

    #if os(iOS)
    private func say(_ toast: Toast) {
        copyToastTask?.cancel()
        copyToast = toast
        AccessibilityNotification.Announcement(toast.message).post()
        copyToastTask = Task { [weak self] in
            try? await Task.sleep(for: ToastCapsule.shown(toast))
            guard !Task.isCancelled else { return }
            self?.clearCopyToast()
        }
    }

    func clearCopyToast() {
        copyToastTask?.cancel()
        copyToastTask = nil
        copyToast = nil
    }
    #endif

    /// `words` with companion HTML pages of `bar`'s reply appended (`ReplyPage.withPageNames`, #41874).
    func textWithPages(_ words: String, for bar: MessageBarInfo) -> String {
        guard !bar.isUser else { return words }
        let transcript = items()
        let reply = bar.starItem ?? transcript.first { $0.id == bar.id }
        return ReplyPage.withPageNames(words, reply: reply, in: transcript)
    }

    func shareMessage(text: String, isUser: Bool, date: Date?, sharedText: String? = nil) -> ShareMessage {
        let session = session()
        return ShareMessage(text: text, isUser: isUser, source: source(), date: date,
                            agent: session?.agentLabel ?? "Claude", showsTerminalMark: session?.isTraex == true,
                            prefersLetterMark: AgentKind.prefersLetterMark(for: session), sharedText: sharedText)
    }

    func pressChanged(_ state: UIGestureRecognizer.State) {
        switch state {
        case .began: pressing = true
        case .ended, .cancelled, .failed: pressing = false; pressEnded = .now
        default: break
        }
    }

    /// A tap or a scroll on the list: ignored while the press that opened the bar is held or has just lifted.
    func dismiss() {
        guard !pressHeld else { return }
        close()
    }

    /// A tap on a reply's code block copies it (#34241), unless it is the lift of the press that opened the bar (a tap
    /// recognizes that too) or something is up over the chat, which that tap closes.
    var takesTap: Bool { !pressHeld && !raised && inPlace == nil }

    private var pressHeld: Bool { pressing || Date.now.timeIntervalSince(pressEnded) <= 0.3 }

    func close() {
        selectAfterLift = nil
        waiting = nil
        if selected != nil || lift != nil || inPlace != nil || link != nil {
            withAnimation(Theme.Motion.conceal) {
                selected = nil
                lift = nil
                inPlace = nil
                link = nil
            }
        }
    }

    /// Selects the lifted message's words where they are: the word at `point` (in the window), or all of them. A
    /// message drawn in parts stays as it is, its parts near the screen laid out (#5291): the text view over them holds
    /// all of its words.
    func selectInPlace(at point: CGPoint?) {
        guard let lift else { return }
        // All of them then: the words move as the rest comes in.
        guard lift.bar.rest == nil else { return readLift { [weak self] _ in self?.selectInPlace(at: nil) } }
        Haptics.tap()
        withAnimation(Theme.Motion.state) { inPlace = InPlaceSelect(at: point) }
    }

    /// Runs `act` with all of a message's words, never with the start of one the page cut: at once, or once the rest is
    /// read. Until then the lifted message's bar says so, or a toast where nothing is lifted, and why when it can't be.
    /// Only the last thing asked for runs.
    func withWhole(_ bar: MessageBarInfo, then act: @escaping (MessageBarInfo) -> Void) {
        stopReading()
        guard let rest = bar.rest else { return act(bar) }
        if lift?.bar.id == bar.id { return readLift(then: act) }
        #if os(iOS)
        say(Toast(String(localized: "Loading the whole message…"), duration: .seconds(60)))
        #endif
        reading = Task { [weak self] in
            let result: Result<String, Error>
            do { result = .success(try await rest.read()) } catch { result = .failure(error) }
            guard !Task.isCancelled, let self else { return }
            reading = nil
            #if os(iOS)
            clearCopyToast()
            #endif
            switch result {
            case .success(let raw): act(bar.whole(raw))
            case .failure(let error):
                Haptics.error()
                #if os(iOS)
                say(Toast(String(localized: "Couldn't load the whole message: \(MessageRest.failure(error))"), style: .error))
                #endif
            }
        }
    }

    /// Reads the rest of the lifted message, and again after a failure; then runs what was tapped meanwhile.
    func readLift(then act: ((MessageBarInfo) -> Void)? = nil) {
        guard let id = lift?.id, let rest = lift?.bar.rest else { return }
        if let act { waiting = act }
        guard lift?.reading != .reading else { return }
        lift?.reading = .reading
        Task { [weak self] in
            do {
                let raw = try await rest.read()
                guard let self, lift?.id == id, let bar = lift?.bar.whole(raw) else { return }
                withAnimation(Theme.Motion.state) {
                    lift?.bar = bar
                    lift?.reading = .read(raw)
                }
                let act = waiting
                waiting = nil
                act?(bar)
            } catch {
                guard let self, lift?.id == id else { return }
                waiting = nil
                let why = MessageRest.failure(error)
                lift?.reading = .failed(why)
                AccessibilityNotification.Announcement(why).post()
            }
        }
    }

    /// Something else was asked for: what waits for the rest of a message does not run any more.
    func stopReading() {
        waiting = nil
        guard let reading else { return }
        reading.cancel()
        self.reading = nil
        #if os(iOS)
        clearCopyToast()
        #endif
    }

    /// Back to the lifted message with its bar.
    func endSelection() {
        guard inPlace != nil else { return }
        withAnimation(Theme.Motion.conceal) { inPlace = nil }
    }
}

#if os(iOS)
/// The chat footer owns the anchor so the toast follows the composer and keyboard without moving either.
struct MessageCopyToast: View {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let menu: MessageMenu

    var body: some View {
        ZStack {
            if let toast = menu.copyToast {
                ToastCapsule(toast: toast)
                    .accessibilityElement(children: .combine)
                    .accessibilityIdentifier("message-copy-toast")
                    .transition(.opacity)
            }
        }
        .fixedSize(horizontal: false, vertical: true)
        .padding(.horizontal, Theme.Space.l)
        .padding(.bottom, Theme.Space.s)
        .alignmentGuide(.top) { $0[.bottom] }
        .allowsHitTesting(false)
        .animation(reduceMotion ? nil : Theme.Motion.standard, value: menu.copyToast != nil)
    }
}
#endif

struct RewindAsk: Identifiable, Equatable {
    var id: String
    var text: String
    var restore: Rewind.Restore? = nil
}

/// Where a rewind to any point starts: the item its confirmation is about, in the conversation it was asked for.
struct RewindStart: Identifiable, Equatable {
    var key: SessionKey
    var id: String
}

struct SelectableText: Identifiable {
    var text: String
    /// Your own message: shown as written, without Markdown (its bubble shows it plain).
    var plain = false
    /// The message's id, for quoting part of it.
    var msg = ""
    /// Its words may be quoted (not a message that has not gone out, #6427).
    var quotable = true
    var id: String { text }
}

extension MessageMenu {
    /// Select Text › Quote (#4549): quotes the picked words of the page's message; nil when the chat does not quote.
    func selectionQuote(of page: SelectableText) -> ((String) -> Void)? {
        guard let quote, page.quotable else { return nil }
        return { picked in quote(picked, page.msg, page.plain, ContextRef.selectionPart) }
    }
}

#if os(iOS)
/// A drag to the left on a message, Telegram's reply (#1058). It fails as soon as the finger goes another way, and
/// the scroll views around it (the chat list, a pager) wait for that: scrolling starts as it always did, while a drag
/// that does go left moves the message and not the list. The drawer and Back take right swipes from the left edge.
/// On something in the message that scrolls sideways and can still go on to the right (a wide table or code block,
/// #5737) it fails too, so that scrolls; at its right end, or anywhere else, the drag quotes.
final class LeftDragRecognizer: UIPanGestureRecognizer {
    private var start: CGPoint?

    override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
        start = touches.first?.location(in: view)
        super.touchesBegan(touches, with: event)
    }

    override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent) {
        if state == .possible, let start, let p = touches.first?.location(in: view) {
            let dx = p.x - start.x, dy = p.y - start.y
            if hypot(dx, dy) > MessageSwipe.decide {
                guard MessageSwipe.takes(dx: dx, dy: dy), !scrollsInstead(at: start) else {
                    state = .failed
                    return
                }
            }
        }
        super.touchesMoved(touches, with: event)
    }

    override func reset() {
        super.reset()
        start = nil
    }

    /// A sideways scroller under where the finger went down has room on to the right: the drag is its.
    private func scrollsInstead(at start: CGPoint) -> Bool {
        guard let view, let window = view.window else { return false }
        return DrawerPan.Coordinator.sidewaysScroller(at: view.convert(start, to: window), in: window, towardsRight: true)
    }

    override func shouldBeRequiredToFail(by other: UIGestureRecognizer) -> Bool {
        other.view is UIScrollView && other is UIPanGestureRecognizer
    }

    // It waits for no one but the scroll views. The message's long press (the action bar) is a child's gesture, which
    // SwiftUI makes this one wait for, and the navigation stack's back pans (the edge, and on iOS 26 anywhere in the
    // content) are around it in a navigation stack: now and then the drag lost those races and never started. A drag
    // that goes left has moved past the press's allowance and is not a way back, so they never both happen.
    private static func standsAside(_ other: UIGestureRecognizer) -> Bool {
        other is UILongPressGestureRecognizer || (other is UIPanGestureRecognizer && !(other.view is UIScrollView))
    }

    override func require(toFail other: UIGestureRecognizer) {
        if Self.standsAside(other) { return }
        super.require(toFail: other)
    }

    override func shouldRequireFailure(of other: UIGestureRecognizer) -> Bool {
        Self.standsAside(other) ? false : super.shouldRequireFailure(of: other)
    }

    override func canBePrevented(by preventing: UIGestureRecognizer) -> Bool {
        Self.standsAside(preventing) ? false : super.canBePrevented(by: preventing)
    }
}

/// The drag as SwiftUI sees it: how far left (≤ 0) while it moves, and where it ended.
struct LeftDrag: UIGestureRecognizerRepresentable {
    var moved: (CGFloat) -> Void
    var ended: (CGFloat) -> Void

    func makeUIGestureRecognizer(context: Context) -> LeftDragRecognizer { LeftDragRecognizer() }

    func handleUIGestureRecognizerAction(_ recognizer: LeftDragRecognizer, context: Context) {
        let x = min(0, recognizer.translation(in: recognizer.view).x)
        switch recognizer.state {
        case .began, .changed: moved(x)
        case .ended: ended(x)
        case .cancelled, .failed: ended(0)
        default: break
        }
    }
}

/// UIKit swipe: it waits for a clear sideways flick and lets scroll views have everything else (a SwiftUI drag on the
/// chat list would take its scrolling).
struct SwipeTo: UIGestureRecognizerRepresentable {
    var direction: UISwipeGestureRecognizer.Direction
    /// Off, it takes no touch at all: another recognizer that wants the same swipe (the system's swipe back from anywhere
    /// on a pushed page, #9971) is not kept waiting on it.
    var enabled = true
    var action: () -> Void

    func makeUIGestureRecognizer(context: Context) -> UISwipeGestureRecognizer {
        let g = UISwipeGestureRecognizer()
        g.direction = direction
        g.isEnabled = enabled
        return g
    }

    func updateUIGestureRecognizer(_ recognizer: UISwipeGestureRecognizer, context: Context) {
        recognizer.isEnabled = enabled
    }

    func handleUIGestureRecognizerAction(_ recognizer: UISwipeGestureRecognizer, context: Context) {
        if recognizer.state == .ended { action() }
    }
}

/// UIKit long press: SwiftUI's own gesture does not say where the finger is. Reports it in the enclosing
/// `messageActionBar` row's coordinates (`MessageMenu.row`), so use it inside one.
struct LongPressAt: UIGestureRecognizerRepresentable {
    var changed: (UIGestureRecognizer.State) -> Void = { _ in }
    var action: (CGPoint) -> Void
    /// How long a finger stays down before a message lifts; a link's own press (`LinkLongPress`) takes the same.
    static let duration: TimeInterval = 0.35

    func makeUIGestureRecognizer(context: Context) -> UILongPressGestureRecognizer {
        let g = UILongPressGestureRecognizer()
        g.minimumPressDuration = Self.duration
        return g
    }

    func handleUIGestureRecognizerAction(_ recognizer: UILongPressGestureRecognizer, context: Context) {
        changed(recognizer.state)
        if recognizer.state == .began { action(context.converter.location(in: .named(MessageMenu.row))) }
    }
}
#endif

extension View {
    /// The pressable part of a message (the bubble / the text). preview: the same part again, lifted over the dimmed chat
    /// when pressed; card: it is words on the page with nothing around them (an answer), lifted on a card of its own.
    /// part: this is that row of the rows a message is drawn in (a long answer, #4970), and preview draws all of the
    /// message, this part marked with `liftPressedPart` and identified by this number (`MessageLift.part`).
    /// opens: the press opens what it pressed instead (your own long message folded, #5676), when it says so; nothing
    /// is lifted then. Asked as the press begins.
    func messageLongPress<P: View>(id: String, card: Bool = false, part: Int? = nil, opens: (() -> Bool)? = nil,
                                   @ViewBuilder preview: @escaping () -> P) -> some View {
        modifier(MessageLongPress(id: id, card: card, part: part, opens: opens, preview: preview))
    }
    /// The whole row of a message: hosts the action bar above the press point and lifts the row above its neighbours.
    /// pending: your message not in the transcript yet (`PendingBubble`, #6427): Copy, Select Text and Share only, no
    /// quote (it may never reach the agent) and no Edit (a waiting one would still go out besides the edited one).
    /// from: who wrote it when that is not the chat's Agent or Persona (a relayed or scheduled message's source, another
    /// session's Claude), for a forward's author.
    /// delete: one only on this phone ends in Delete (#4626), on the bar and in the plain context menu alike.
    func messageActionBar(id: String, text: String, isUser: Bool, date: Date? = nil, pending: Bool = false, from: String? = nil,
                          delete: MessageBarDelete? = nil, starItem: Item? = nil, showsStar: Bool = true,
                          showsShortcuts: Bool = true, quiet: Bool = false, rest: MessageRest? = nil) -> some View {
        let bar = MessageBarInfo(id: id, text: text, isUser: isUser, date: date, pending: pending, from: from,
                                 delete: delete, starItem: starItem, showsShortcuts: showsShortcuts, quiet: quiet, rest: rest)
        return modifier(MessageActionBarHost(bar: bar, showsStar: showsStar))
    }
}

private struct MessageLongPress<P: View>: ViewModifier {
    @Environment(MessageMenu.self) private var menu: MessageMenu?
    @Environment(\.messageBar) private var bar
    let id: String
    let card: Bool
    let part: Int?
    let opens: (() -> Bool)?
    let preview: () -> P
    /// Where the part is, kept without drawing anything again (it changes on every scrolled frame).
    @State private var place = LiftPlace()
    /// Pressed: the environment here is read (`EnvironmentCapture`, for one frame), then the part is lifted.
    @State private var capturing = false

    func body(content: Content) -> some View {
        if let menu {
            RecordsOffer(place: place) { content }
                #if DEBUG
                .modifier(LiftLinesReader { [id] in LiftLines.shared.chat[id] = $0 })
                #endif
                .onGeometryChange(for: LiftPlace.Frames.self) { g in
                    LiftPlace.Frames(global: g.frame(in: .global), row: g.frame(in: .named(MessageMenu.row)))
                } action: { place.frames = $0 }
                .gesture(LongPressAt(changed: menu.pressChanged) { p in
                    if let opens, opens() { return } // it opened (with its own tap of the haptics), no bar
                    Haptics.tap()
                    menu.anchor = p
                    capturing = true
                })
                // The screenshot switches (`showMenu`, `showRewind`) pick a message without a press.
                .onChange(of: menu.selected == id) { _, on in
                    guard on, menu.lift?.bar.id != id else { return }
                    if menu.selectAfterLift == id {
                        guard bar?.showsShortcuts == true else { return }
                        menu.anchor = CGPoint(x: place.frames.row.midX, y: place.frames.row.midY)
                    }
                    capturing = true
                }
                .background {
                    if capturing {
                        EnvironmentCapture { env in
                            capturing = false
                            place.environment = env
                            lift(menu)
                        }
                    }
                }
        } else {
            content
        }
    }

    private func lift(_ menu: MessageMenu) {
        guard let bar else { return }
        menu.stopReading()
        let f = place.frames
        let press = CGPoint(x: menu.anchor.x - f.row.minX, y: menu.anchor.y - f.row.minY)
        // Drawn over the page, outside the chat, in the environment it had in the chat (`MessageLift.environment`).
        let shown = preview()
            .environment(\.chatPin, nil) // what opens in the copy does not move the chat under it
            #if DEBUG
            .modifier(LiftLinesReader { LiftLines.shared.lift = $0 })
            #endif
        #if DEBUG
        LiftLines.shared.lift = ""
        LiftLines.shared.select = ""
        #endif
        // All of a message drawn in parts is as tall as it takes, at the part's width.
        let offer = part != nil ? place.offer.map { ProposedViewSize(width: $0.width, height: nil) } : place.offer
        withAnimation(Theme.Motion.state) {
            menu.selected = id
            menu.lift = MessageLift(bar: bar, frame: f.global, press: press, preview: AnyView(shown), card: card,
                                    offer: offer, environment: place.environment, part: part)
        }
        menu.readLift()
        if menu.selectAfterLift == id {
            menu.selectAfterLift = nil
            menu.selectInPlace(at: nil)
        }
    }
}

/// Hands over the environment it is in once, when it appears: read only then, so the views around it don't depend on
/// all of it the rest of the time.
private struct EnvironmentCapture: View {
    @Environment(\.self) private var values
    let got: (EnvironmentValues) -> Void

    var body: some View {
        Color.clear.onAppear { got(values) }
    }
}

/// How a drag on a message quotes it (#1058).
enum MessageSwipe {
    /// How far the finger travels before the drag is told to be sideways or not.
    static let decide: CGFloat = 10
    /// Sideways is this much more across than down.
    static let slope: CGFloat = 1.3
    /// How far left a message goes before letting go quotes it: past this, a tap of the haptics and the icon fills.
    static var threshold: CGFloat { Theme.Size.tapTarget * 1.5 }
    /// Past the threshold the message follows the finger at this rate (a rubber band).
    static let stretch: CGFloat = 0.25

    static func takes(dx: CGFloat, dy: CGFloat) -> Bool {
        -dx > abs(dy) * slope
    }

    /// Where the message sits for a drag of `x` (≤ 0).
    static func offset(_ x: CGFloat) -> CGFloat {
        x >= -threshold ? x : -threshold + (x + threshold) * stretch
    }
}

private struct MessageActionBarHost: ViewModifier {
    @Environment(MessageMenu.self) private var menu: MessageMenu?
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    #if os(iOS)
    @Environment(\.layoutDirection) private var direction
    #endif
    let bar: MessageBarInfo
    let showsStar: Bool
    #if os(iOS)
    @Environment(\.messagePlacementHub) private var hub
    #endif
    private var placement: UIPlacementProjection? {
        #if os(iOS)
        hub?.messageShellPlacements.messages
        #else
        nil
        #endif
    }
    @State private var drag: CGFloat = 0
    @State private var armed = false

    func body(content: Content) -> some View {
        if let menu {
            row(content, menu)
                #if os(iOS)
                .overlay(alignment: .topTrailing) {
                    // Chat rows leave a gutter on either side. The mark fits there without covering the message.
                    if showsStar { StarredChatMark(item: bar.starItem).offset(x: direction == .rightToLeft ? -Theme.Space.l : Theme.Space.l) }
                }
                #endif
                .environment(\.messageBar, bar)
                .coordinateSpace(.named(MessageMenu.row))
                .zIndex(menu.selected == bar.id ? 1 : 0)
        } else {
            content.contextMenu {
                CopyButton(text: bar.text, asMarkdown: !bar.isUser)
                if let delete = bar.delete, MessageFooterPlacement.delete.visibility(in: placement) != .hidden {
                    Button(role: .destructive, action: delete.run) { Label(delete.title, systemImage: Theme.Icon.delete) }
                }
            }
        }
    }

    @ViewBuilder private func row(_ content: Content, _ menu: MessageMenu) -> some View {
        #if os(iOS)
        VStack(alignment: bar.isUser ? .trailing : .leading, spacing: Theme.Space.flush) {
            swipeable(content, menu)
                .modifier(ReactionRow(bar: bar))
            if bar.showsShortcuts, let placement, !placement.pinnedDeviceEntries.isEmpty {
                MessagePinnedActions(bar: bar, menu: menu, placement: placement)
            }
        }
        #else
        swipeable(content, menu)
        #endif
    }

    /// The row as a drag to the left moves it, with the reply icon coming in at the right (#1058).
    @ViewBuilder private func swipeable(_ content: Content, _ menu: MessageMenu) -> some View {
        #if os(iOS)
        if menu.swipeQuotes && !bar.pending {
            content
                .offset(x: MessageSwipe.offset(drag))
                .overlay(alignment: .trailing) {
                    if drag < 0 {
                        let progress = min(1, -drag / MessageSwipe.threshold)
                        ThemedIcon(Theme.Icon.reply)
                            .font(Theme.Font.labelStrong)
                            .foregroundStyle(armed ? Color.white : Color.secondary)
                            .scaledFrame(width: Theme.Size.wellM, height: Theme.Size.wellM)
                            .background(armed ? AnyShapeStyle(Theme.accent) : AnyShapeStyle(Theme.Fill.chip), in: .circle)
                            .scaleEffect(0.6 + 0.4 * progress)
                            .opacity(progress)
                            .padding(.trailing, Theme.Space.s)
                            .accessibilityHidden(true)
                    }
                }
                .gesture(LeftDrag(moved: moved, ended: ended))
                .accessibilityAction(named: "Quote") { quote(menu) }
        } else {
            content
        }
        #else
        content
        #endif
    }

    private func moved(_ x: CGFloat) {
        menu?.close()
        drag = x
        let past = -x >= MessageSwipe.threshold
        if past != armed {
            armed = past
            if past { Haptics.tap() }
        }
    }

    private func ended(_ x: CGFloat) {
        if armed, let menu { quote(menu) }
        armed = false
        withAnimation(reduceMotion ? nil : Theme.Motion.springBack) { drag = 0 }
    }

    private func quote(_ menu: MessageMenu) {
        menu.withWhole(bar) { menu.quote?(menu.textWithPages($0.text, for: $0), $0.id, $0.isUser, nil) }
    }
}

struct StarredMenuAction {
    let title: String
    let symbol: String
    let perform: () -> Void
}

struct MessageActionBar: View {
    let id: String
    let menu: MessageMenu
    let width: CGFloat
    let columns: Int
    let actions: [Action]
    let starredAction: StarredMenuAction?
    let selects: Bool
    /// The rest of the message is on its way, or could not be read.
    var reading: MessageLift.Reading? = nil

    static let height: CGFloat = 62
    static let item: CGFloat = 58
    /// The bar's items stay at the default text size, as the system's tab bars and toolbars do, so every word that fits
    /// there fits at every size up to the accessibility ones; a long press shows an item's name large (Large Content
    /// Viewer, #5019).
    static let barTypeSize: DynamicTypeSize = .large
    static func width(isUser: Bool, more: Bool = false) -> CGFloat { width(count: (isUser ? 5 : 4) + (more ? 1 : 0)) }
    static func width(count: Int) -> CGFloat { item * CGFloat(count) + 12 }
    /// Each action's width when the bar is `width` wide.
    static func itemWidth(_ width: CGFloat, count: Int) -> CGFloat { min(item, (width - 12) / CGFloat(max(count, 1))) }
    /// Resolved Edit action label and disabled look for a user message (#18238).
    /// Nil hides Edit (non-user, pending, read-only history, image-only, archived, or read-only session).
    static func editAction(id: String, isUser: Bool, menu: MessageMenu, pending: Bool) -> (title: String, dimmed: Bool)? {
        guard isUser, !pending, !menu.viewingHistory() else { return nil }
        return editAction(menu.editEligibility(id))
    }

    private static func editAction(_ eligibility: RewindEditEligibility?) -> (title: String, dimmed: Bool)? {
        guard let eligibility else {
            return (String(localized: "Edit [Message Menu 051836]"), false)
        }
        guard eligibility.showEditAction else { return nil }
        switch eligibility.actionLabel {
        case .none:
            return nil
        case .editAsNew:
            return (String(localized: "Edit as new [Message Menu]"), false)
        case .edit:
            return (String(localized: "Edit [Message Menu 051836]"), !eligibility.canEditInPlace)
        }
    }

    /// How many actions the bar has for this message.
    static func count(id: String, isUser: Bool, menu: MessageMenu, pending: Bool = false, deletes: Bool = false, item: Item? = nil) -> Int {
        if pending { return 3 + (deletes ? 1 : 0) }
        return 4
            + (editAction(id: id, isUser: isUser, menu: menu, pending: pending) != nil ? 1 : 0)
            + (forks(id: id, isUser: isUser, menu: menu) ? 1 : 0)
            + (rewinds(id: id, isUser: isUser, menu: menu, item: item) ? 1 : 0)
    }
    /// Your own message offers Rewind when the session supports it (including assistant conversations with
    /// `capabilities.rewind == true`, #18238) and the message is eligible (or only transiently blocked so the dialog explains why).
    static func rewinds(id: String, isUser: Bool, menu: MessageMenu, item: Item? = nil) -> Bool {
        guard menu.offersRewind, !menu.viewingHistory() else { return false }
        if let point = menu.rewindsToPoint(id, item) { return point }
        guard isUser, menu.rewind != nil else { return false }
        return rewinds(id: id, menu: menu, eligibility: menu.editEligibility(id))
    }

    private static func rewinds(id: String, menu: MessageMenu, eligibility: RewindEditEligibility?) -> Bool {
        if let eligibility {
            let entryOK = Rewind.entry(of: id, anyLine: menu.rewindOffer().declared) != nil
            return entryOK && (eligibility.canRewind || eligibility.blockReason?.isTransient == true)
        }
        return menu.rewindBlock() != nil && Rewind.entry(of: id, anyLine: menu.rewindOffer().declared) != nil
    }
    /// Forward in Share's place (#3807): on iPhone and iPad, for a message in the transcript of a chat that forwards.
    static func forwards(menu: MessageMenu, pending: Bool) -> Bool {
        #if os(iOS)
        return !pending && menu.forward != nil
        #else
        return false
        #endif
    }

    /// Select Messages, a row of its own under the actions (#9468, as Telegram's menu ends in Select): on iPhone and iPad,
    /// for a message in the transcript of a chat that selects.
    static func selects(id: String, menu: MessageMenu, pending: Bool, placement: UIPlacementProjection? = nil) -> Bool {
        #if os(iOS)
        return !pending && menu.select != nil && MessageFooterPlacement.selectMessages.visibility(in: placement) != .hidden
            && menu.selectable(id)
        #else
        return false
        #endif
    }

    /// The action grid is one section. Each full-width row adds a section, with dividers only between sections.
    static func height(selects: Bool, stars: Bool = false, reading: Bool = false, rows: Int = 1) -> CGFloat {
        let extras = (selects ? 1 : 0) + (stars ? 1 : 0) + (reading ? 1 : 0)
        let sections = (rows > 0 ? 1 : 0) + extras
        return CGFloat(rows) * height + CGFloat(extras) * selectRow + CGFloat(max(sections - 1, 0)) * Theme.Size.hairline
    }
    /// The Select Messages row's height: a list row's.
    static let selectRow: CGFloat = 44

    /// A reply ends in ⋯ with Branch to New Chat when the session can fork and the reply is a Claude transcript line of its
    /// own (`<uuid>#<n>`). Hidden while viewing a read-only historical branch.
    static func forks(id: String, isUser: Bool, menu: MessageMenu) -> Bool {
        guard !isUser, !menu.viewingHistory(), menu.fork != nil, menu.canFork(), let line = id.split(separator: "#").first, id.contains("#") else { return false }
        return UUID(uuidString: String(line)) != nil
    }

    /// The lift and the message's shortcuts use the same actions and eligibility checks.
    struct Action: Identifiable {
        let placement: MessageFooterPlacement
        var title: String
        var symbol: String
        var closes = true
        var tint: Color? = nil
        var dimmed = false
        var perform: () -> Void
        var id: String { placement.rawValue }
    }

    static func actions(for bar: MessageBarInfo, menu: MessageMenu, placement: UIPlacementProjection?,
                        memoScope: String = "", pinned: Bool = false, translate: (() -> Void)? = nil,
                        usage: ReplyUsageView? = nil, star: StarredMenuAction? = nil,
                        pasteboard: UIPasteboard = .general) -> [Action] {
        func choice(_ action: MessageFooterPlacement) -> UIPlacementVisibility? { placement?.deviceVisibility(of: action.id) }
        func shows(_ action: MessageFooterPlacement) -> Bool {
            (choice(action) ?? action.nativeVisibility) == (pinned ? .pinned : .more)
        }
        let id = bar.id
        let text = bar.text
        let isUser = bar.isUser
        let pending = bar.pending
        var all: [Action] = []
        if shows(.copy) {
            all.append(Action(placement: .copy, title: String(localized: "Copy [Message Menu 63d90d]"), symbol: Theme.Icon.copy) {
                let reply = isUser ? nil : bar.starItem
                let copied = reply.map { ReplyTranslations.shared.copied(row: RowMemo.renderKey(memoScope, $0), text: text) }
                menu.copy(menu.textWithPages(copied ?? text, for: bar), asMarkdown: !isUser, to: pasteboard)
            })
        }
        if shows(.selectText) {
            all.append(Action(placement: .selectText, title: String(localized: "Select Text [Message Menu 4d8efc]"),
                              symbol: Theme.Icon.select, closes: false) {
                if pinned {
                    // The list closes the previous lift on taps, then this shortcut opens its selection.
                    Task { [weak menu = menu] in
                        menu?.selectAfterLift = id
                        menu?.selected = id
                    }
                } else {
                    menu.selectInPlace(at: nil)
                }
            })
        }
        if shows(.quote), !pending {
            all.append(Action(placement: .quote, title: String(localized: "Quote"), symbol: "quote.opening") {
                menu.quote?(menu.textWithPages(text, for: bar), id, isUser, nil)
            })
        }
        let forwards = Self.forwards(menu: menu, pending: pending)
        if forwards, shows(.forward) {
            all.append(Action(placement: .forward, title: String(localized: "Forward [Message Menu]"), symbol: Theme.Icon.forwardMessage) {
                menu.forward?(bar)
            })
        }
        if shows(.shareImage), choice(.shareImage) != nil || !forwards || choice(.forward) == .hidden {
            let title = choice(.shareImage) == nil && !forwards ? String(localized: "Share") : String(localized: "Share as Image…")
            all.append(Action(placement: .shareImage, title: title, symbol: Theme.Icon.share) {
                let base = forwards && (isUser || bar.from != nil) ? ForwardMessage.body(text, limit: .max) : text
                let shared = menu.textWithPages(base, for: bar)
                menu.sharing = menu.shareMessage(text: base, isUser: isUser, date: bar.date,
                                                 sharedText: shared == base ? nil : shared)
            })
        }
        if shows(.translate), let translate {
            all.append(Action(placement: .translate, title: String(localized: "Translate [Reply]"), symbol: Theme.Icon.translate) {
                Haptics.tap()
                translate()
            })
        }
        if shows(.turnUsage), choice(.turnUsage) != nil, let usage {
            all.append(Action(placement: .turnUsage, title: String(localized: "Usage"), symbol: Theme.Icon.topicProgress) {
                menu.turnUsage = usage
            })
        }
        let allowsEdit = isUser && !pending && !menu.viewingHistory()
        let showsEdit = allowsEdit && shows(.edit)
        // Any turn or reply where the conversation takes it, whoever wrote it; its confirmation says what goes.
        let point = pending || !menu.offersRewind || menu.viewingHistory() || !shows(.rewindConversation) ? nil : menu.rewindsToPoint(id, bar.starItem)
        let showsRewind = point == nil && allowsEdit && menu.offersRewind && menu.rewind != nil && (shows(.rewindConversation) || shows(.rewindCode))
        // The lift resolves one message on demand. The shortcut reads just that transcript entry.
        let eligibility: RewindEditEligibility? = if showsEdit || showsRewind {
            if pinned { bar.starItem.flatMap { menu.shortcutEligibility?($0) } }
            else { menu.editEligibility(id) }
        } else { nil }
        let mayEdit = !pinned || eligibility != nil
        if showsEdit, mayEdit, let edit = Self.editAction(eligibility) {
            all.append(Action(placement: .edit, title: edit.title, symbol: Theme.Icon.edit, dimmed: edit.dimmed) {
                if let editByID = menu.editByID { editByID(id, text) } else { menu.edit?(text) }
            })
        }
        let asks = showsRewind && mayEdit && rewinds(id: id, menu: menu, eligibility: eligibility)
        let custom = asks && (choice(.rewindConversation) != nil || choice(.rewindCode) != nil)
        if point == true || (asks && shows(.rewindConversation)) {
            let title = custom ? Rewind.Restore.conversation.title : String(localized: "Rewind")
            all.append(Action(placement: .rewindConversation, title: title, symbol: Theme.Icon.rewindChat) {
                if point == true { menu.askRewind(to: id) }
                else { menu.rewinding = RewindAsk(id: id, text: text, restore: custom ? .conversation : nil) }
            })
        }
        if custom, shows(.rewindCode), menu.rewindOffer().code {
            all.append(Action(placement: .rewindCode, title: Rewind.Restore.codeAndConversation.title, symbol: Theme.Icon.rewindChat) {
                menu.rewinding = RewindAsk(id: id, text: text, restore: .codeAndConversation)
            })
        }
        if shows(.fork), forks(id: id, isUser: isUser, menu: menu) {
            let custom = choice(.fork) != nil
            all.append(Action(placement: .fork, title: custom ? String(localized: "Branch to New Chat") : String(localized: "More"),
                              symbol: custom ? Theme.Icon.forkChat : Theme.Icon.more) { menu.more = id })
        }
        if pinned, shows(.star), let star {
            all.append(Action(placement: .star, title: star.title, symbol: star.symbol, perform: star.perform))
        }
        if shows(.delete), let delete = bar.delete {
            all.append(Action(placement: .delete, title: delete.title, symbol: Theme.Icon.delete, tint: Theme.danger, perform: delete.run))
        }
        // Only the start of the message is here: what takes its words waits for the rest, dimmed while it is read.
        if bar.rest != nil {
            let dimmed = !pinned && menu.lift?.reading == .reading
            all = all.map { action in
                var action = action
                switch action.placement {
                case .copy, .quote, .forward, .shareImage:
                    let place = action.placement
                    action.closes = false
                    action.dimmed = dimmed
                    action.perform = {
                        menu.withWhole(bar) { whole in
                            actions(for: whole, menu: menu, placement: placement, memoScope: memoScope, pinned: pinned,
                                    pasteboard: pasteboard)
                                .first { $0.placement == place }?.perform()
                            if !pinned { menu.close() }
                        }
                    }
                case .selectText: action.dimmed = dimmed
                default: break
                }
                return action
            }
        }
        // A shortcut tapped while an earlier one still reads its message takes its place, whatever it does.
        if pinned {
            all = all.map { action in
                var action = action
                let perform = action.perform
                action.perform = { menu.stopReading(); perform() }
                return action
            }
        }
        if pinned, let placement {
            let byID = Dictionary(uniqueKeysWithValues: all.map { ($0.placement.id, $0) })
            return placement.pinnedDeviceEntries.compactMap { byID[$0] }
        }
        return all
    }

    private var itemWidth: CGFloat { Self.itemWidth(width, count: columns) }

    var body: some View {
        VStack(spacing: Theme.Space.flush) {
            if let reading {
                readingRow(reading)
                if !actions.isEmpty || starredAction != nil || selects { Divider().frame(width: width) }
            }
            ForEach(Array(stride(from: 0, to: actions.count, by: columns)), id: \.self) { start in
                HStack(spacing: Theme.Space.flush) {
                    ForEach(actions[start..<min(start + columns, actions.count)]) { action($0) }
                }
                .padding(.horizontal, Theme.Space.sm)
                .frame(width: width, height: Self.height)
            }
            if let star = starredAction {
                if !actions.isEmpty { Divider().frame(width: width) }
                Button {
                    star.perform()
                    menu.close()
                } label: {
                    HStack(spacing: Theme.Space.s) {
                        ThemedIcon(star.symbol).font(Theme.Font.heading).scaledFrame(height: Theme.Size.iconS)
                        Text(star.title).font(Theme.Font.secondary).lineLimit(1).minimumScaleFactor(0.8)
                        Spacer(minLength: Theme.Space.flush)
                    }
                    .padding(.horizontal, Theme.Space.l)
                    .frame(width: width, height: Self.selectRow)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(star.title)
                .accessibilityIdentifier("chat.starMessage")
            }
            if selects {
                if !actions.isEmpty || starredAction != nil { Divider().frame(width: width) }
                selectRow(width: width)
            }
        }
        .dynamicTypeSize(...Self.barTypeSize)
        .liftBarSurface()
    }

    /// A message the page cut: the rest is on its way, or why it is not (an action that needs it asks again).
    @ViewBuilder private func readingRow(_ reading: MessageLift.Reading) -> some View {
        HStack(spacing: Theme.Space.s) {
            if case .failed(let why) = reading {
                Text("Couldn't load the whole message: \(why)").foregroundStyle(Theme.danger).minimumScaleFactor(0.8)
                    .accessibilityIdentifier("message-rest-failed")
            } else {
                ProgressView().controlSize(.small)
                Text("Loading the whole message…").foregroundStyle(.secondary)
                    .accessibilityIdentifier("message-rest-loading")
            }
            Spacer(minLength: Theme.Space.flush)
        }
        .font(Theme.Font.label)
        .lineLimit(2)
        .padding(.horizontal, Theme.Space.l)
        .frame(width: width, height: Self.selectRow)
    }

    /// Select Messages (#9468): the chat starts selecting with this message picked. As wide as the actions above it.
    private func selectRow(width: CGFloat) -> some View {
        let title = String(localized: "Select Messages [Message Menu]")
        return Button {
            menu.select?(id)
            menu.close()
        } label: {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.pickMessages).font(Theme.Font.heading).scaledFrame(height: Theme.Size.iconS)
                Text(title).font(Theme.Font.secondary).lineLimit(1).minimumScaleFactor(0.8)
                Spacer(minLength: Theme.Space.flush)
            }
            .padding(.horizontal, Theme.Space.l)
            .frame(width: width, height: Self.selectRow)
            .foregroundStyle(.primary)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(title)
        .accessibilityShowsLargeContentViewer { ThemedIcon(Theme.Icon.pickMessages); Text(title) }
        .accessibilityIdentifier("chat.selectMessages")
    }

    private func action(_ item: Action) -> some View {
        Button {
            item.perform()
            if item.closes { menu.close() }
        } label: { label(item) }
        .buttonStyle(.plain)
        .accessibilityLabel(item.title) // its word only, not the symbol's own name too
        .accessibilityShowsLargeContentViewer { ThemedIcon(item.symbol); Text(item.title) }
    }

    @ViewBuilder private func label(_ item: Action) -> some View {
        VStack(spacing: Theme.Space.xs) {
            // Symbols differ in height: a fixed box keeps every label on one line.
            ThemedIcon(item.symbol).font(Theme.Font.heading).scaledFrame(height: Theme.Size.iconS)
            Text(item.title).font(Theme.Font.label).lineLimit(1).minimumScaleFactor(0.8) // Select Text on a narrow bar
        }
        .frame(width: itemWidth, height: Self.height)
        .foregroundStyle(item.tint.map { AnyShapeStyle($0) }
                         ?? (item.dimmed ? AnyShapeStyle(HierarchicalShapeStyle.tertiary) : AnyShapeStyle(HierarchicalShapeStyle.primary)))
        .contentShape(.rect)
    }
}

#if os(iOS)
extension EnvironmentValues {
    @Entry var messagePlacementHub: HubLink?
}

private struct MessagePinnedActions: View {
    @Environment(\.replyUsage) private var usage
    @Environment(\.replyAnswers) private var answers
    @Environment(\.replyTranslationGroup) private var translationGroup
    @Environment(\.rowMemoScope) private var rowScope
    @Environment(\.reactionStore) private var reactions
    @Environment(\.starredChat) private var starred
    let bar: MessageBarInfo
    let menu: MessageMenu
    let placement: UIPlacementProjection

    var body: some View {
        let translate = pins(.translate) ? ReplyTranslations.shared.menuAction(
            for: bar, group: translationGroup, memoScope: rowScope, finished: answers.contains(bar.id), includesFooter: true
        ) : nil
        let target = pins(.react) ? ReactionTarget(bar, store: reactions) : nil
        let picker = target?.display.writable == true ? target : nil
        let actions = MessageActionBar.actions(for: bar, menu: menu, placement: placement, memoScope: rowScope, pinned: true,
                                               translate: translate, usage: pins(.turnUsage) ? usage[bar.id] : nil,
                                               star: pins(.star) ? starred?.action(for: bar) : nil)
        if !actions.isEmpty || picker != nil {
            ViewThatFits(in: .horizontal) {
                buttons(actions, picker: picker).fixedSize(horizontal: true, vertical: false)
                ScrollView(.horizontal) { buttons(actions, picker: picker) }.scrollIndicators(.hidden)
            }
            .frame(maxWidth: .infinity, alignment: bar.isUser ? .trailing : .leading)
        }
    }

    private func pins(_ action: MessageFooterPlacement) -> Bool {
        placement.deviceVisibility(of: action.id) == .pinned
    }

    private func buttons(_ actions: [MessageActionBar.Action], picker: ReactionTarget?) -> some View {
        HStack(spacing: Theme.Space.flush) {
            ForEach(placement.pinnedDeviceEntries, id: \.self) { id in
                if id == MessageFooterPlacement.react.id, let picker {
                    PinnedReactionPicker(target: picker)
                } else if let action = actions.first(where: { $0.placement.id == id }) {
                    Button {
                        if action.closes { menu.close() }
                        action.perform()
                    } label: {
                        ThemedIcon(action.symbol)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(action.tint.map { AnyShapeStyle($0) }
                                ?? AnyShapeStyle(action.dimmed ? HierarchicalShapeStyle.tertiary : .secondary))
                            .tapTargetFrame()
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(action.title)
                    .accessibilityShowsLargeContentViewer { ThemedIcon(action.symbol); Text(action.title) }
                    .accessibilityIdentifier("message-shortcut-" + action.id)
                }
            }
        }
    }
}
#endif

extension View {
    /// The bar's surface over the dimmed chat: its own fill, a hairline edge and a soft shadow. The link layer's address
    /// and menu (#26211) sit on the same.
    func liftBarSurface() -> some View {
        background(Theme.Lift.bar, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            // Its edge over the dimmed chat.
            .overlay(RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).stroke(Theme.cardStroke, lineWidth: 0.5))
            .shadow(color: .black.opacity(0.25), radius: 10, y: 4)
    }
}
