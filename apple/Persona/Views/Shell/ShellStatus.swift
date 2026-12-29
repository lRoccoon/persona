import BeautifulUI
import SwiftUI

/// The hub's link in the shell (docs/apple/shell.md「Connection status and toasts」): Waiting for Network / Connecting… / Updating…, floating just under
/// the top bar like a toast, in the toast window (`ToastWindow`): it takes no touches and moves nothing (#413). It used
/// to take a row of room under the status bar through the window's safe area, and folding that row made SwiftUI lay
/// Agents' navigation stack out again: the list jumped some 210 pt for a few frames and, 2 times in 12, the navigation
/// bar folded the search field pulled out of it.
///
/// The app's toasts float the same way, under the link's pill while it shows (#1053).
@MainActor @Observable final class ShellNotices {
    enum Item: Equatable {
        case link(ConnectionStatus.Phase)
    }

    /// What shows; nil while the hub is reached.
    private(set) var shown: Item?
    /// How many times the link's state came and went (`probe.shell`: a toast must not bring it).
    private(set) var opened = 0
    private(set) var folded = 0
    /// How many views in front say the link in their own title (an agent's chat, Inbox, Machines: `titleSaysLink()`). While
    /// any does the pill stays away: it repeated Connecting… just under the chat's title.
    private(set) var titles = 0
    /// The link's state as the pill shows it: nil while the hub is reached or a title in front already says it.
    var pill: ConnectionStatus.Phase? {
        guard titles == 0, case .link(let phase)? = shown else { return nil }
        return phase
    }

    func titleShowsLink(_ on: Bool) {
        titles = max(0, titles + (on ? 1 : -1))
    }

    func linkChanged(_ phase: ConnectionStatus.Phase) {
        let want: Item? = phase == .online ? nil : .link(phase)
        guard want != shown else { return }
        if want == nil { folded += 1 } else if shown == nil { opened += 1 }
        #if DEBUG
        ShellTrace.shared.note("link \(want == nil ? "fine" : "shows")")
        #endif
        withAnimation(Theme.Motion.standard) { shown = want }
    }
}

/// The link's state in a capsule, floating in the toast window.
struct ShellLinkPill: View {
    let phase: ConnectionStatus.Phase
    var body: some View {
        ConnectionLabel(phase: phase, compact: true)
            .padding(.horizontal, Theme.Space.m)
            .scaledFrame(height: Theme.Size.icon)
            .modifier(ShellStatusSurface())
            .allowsHitTesting(false)
    }
}

/// The link pill's capsule: a material, or in the BeautifulUI style its raised capsule.
struct ShellStatusSurface: ViewModifier {
    func body(content: Content) -> some View {
        content.statusCapsuleSurface()
    }
}

/// The shell's hooks into its window: the toast window above it (`ToastWindow`), and whether a finger is on the screen
/// for the pager (`ShellPager.fingers`): a recognizer on the window that only watches (it never begins, delays or
/// cancels a touch).
struct ShellWindowHooks: UIViewRepresentable {
    let notices: ShellNotices
    let pager: ShellPager

    func makeUIView(context: Context) -> Host {
        let v = Host()
        v.isUserInteractionEnabled = false
        v.isAccessibilityElement = false
        v.notices = notices
        v.pager = pager
        return v
    }

    func updateUIView(_ v: Host, context: Context) {
        v.notices = notices
        v.pager = pager
    }

    static func dismantleUIView(_ v: Host, coordinator: ()) {
        v.toasts?.close()
    }

    final class Host: UIView {
        weak var notices: ShellNotices?
        weak var pager: ShellPager?
        private var watcher: Watcher?
        private(set) var toasts: ToastWindow?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            if let watcher { watcher.view?.removeGestureRecognizer(watcher) }
            guard let window else { return }
            let w = Watcher()
            w.touching = { [weak self] down in self?.pager?.fingers(down: down) }
            window.addGestureRecognizer(w)
            watcher = w
            if toasts?.over !== window, let notices {
                toasts?.close()
                toasts = ToastWindow(over: window, notices: notices)
            }
        }
    }

    final class Watcher: UIGestureRecognizer, UIGestureRecognizerDelegate {
        /// A finger is down, as the touches come and go.
        var touching: (Bool) -> Void = { _ in }
        private var down = 0

        override init(target: Any? = nil, action: Selector? = nil) {
            super.init(target: target, action: action)
            cancelsTouchesInView = false
            delaysTouchesBegan = false
            delaysTouchesEnded = false
            delegate = self
        }

        func gestureRecognizer(_ g: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith other: UIGestureRecognizer) -> Bool { true }

        override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
            if down == 0 { touching(true) }
            down += touches.count
        }

        override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) { lift(touches) }
        override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) { lift(touches) }

        private func lift(_ touches: Set<UITouch>) {
            down = max(0, down - touches.count)
            guard down == 0 else { return }
            touching(false)
            state = .failed // back to .possible for the next touch; it never began
        }
    }
}
/// A window above the call's bar (`CallWindow`, iOS) whose content is placed for the pages' top bars, as the toasts'
/// is (just below them): while the bar shows, it gets the bar's room as the pages under it do, so a toast never lies
/// on a top bar the bar moved down (the dictation refusal's note lay on an Agent conversation's title).
@MainActor protocol TakesCallBarRoom: AnyObject {}

/// The shell's toasts (`AppModel.toast`) over everything in its scene, the drawer, the pages and a sheet over them, in a
/// window of their own above the shell's: it takes no touches, so what is under a toast takes the tap (a toast over the
/// top bar's switch took the tap meant for it, 2026-11-02), and it moves nothing (opening the status row for a toast
/// pushed the pages and the drawer down and back, #1053). Under the link's pill while that shows; the keyboard is at
/// the bottom, out of its way. Regular-width tabs have one too, without the pill (`ToastWindowHook`).
@MainActor final class ToastWindow {
    private(set) weak var over: UIWindow?
    private var window: UIWindow?

    /// `notices`: the hub's link to float above the toast (the shell's); nil for none.
    init(over shell: UIWindow, notices: ShellNotices?) {
        over = shell
        guard let scene = shell.windowScene else { return }
        let w = PassThrough(windowScene: scene)
        let hit = w.touchable
        w.windowLevel = .normal + 1
        w.backgroundColor = .clear
        // Settings › Appearance › Light & Dark reaches every window of the scene as it changes (`ColorSchemeChoice`); this one starts as the shell's.
        w.overrideUserInterfaceStyle = shell.overrideUserInterfaceStyle
        let host = ToastWindowHost(rootView: ToastWindowRoot(model: AppModel.shared, notices: notices, over: { [weak shell] in shell }) { hit.rect = $0 })
        host.view.backgroundColor = .clear
        host.shell = shell
        w.rootViewController = host
        w.isHidden = false
        window = w
    }

    func close() {
        window?.isHidden = true
        window = nil
    }

    /// Where a touch is taken: the toast's buttons (Undo, and View beside it), a little around them; nowhere when it has
    /// none.
    final class Touchable {
        var rect = CGRect.null
    }

    /// Takes no touch but on the toast's button: every other one goes to the windows below.
    private final class PassThrough: UIWindow, TakesCallBarRoom {
        let touchable = Touchable()

        override func hitTest(_ point: CGPoint, with event: UIEvent?) -> UIView? {
            guard !touchable.rect.isNull, touchable.rect.insetBy(dx: -Theme.Space.s, dy: -Theme.Space.s).contains(point) else { return nil }
            return super.hitTest(point, with: event)
        }
    }
}

/// The toast window's controller. Its window is above the shell's, so it decides the status bar: it decides as UIKit
/// would in the shell's window alone, from the root, the presented controllers that are full screen or capture the
/// status bar (a sheet, a popover or a cover that does not capture leaves it to the page under it), and their
/// `childForStatusBarHidden` / `Style`. A plain hosting controller kept the status bar shown whatever the page asked:
/// the image viewer with its bars hidden, the system's full-screen video player (#18225).
private final class ToastWindowHost: UIHostingController<ToastWindowRoot> {
    weak var shell: UIWindow?

    #if os(iOS)
    /// The controller deciding the status bar in the shell's window.
    private var decider: UIViewController? {
        var decider = shell?.rootViewController
        var next = decider?.presentedViewController
        while let p = next, !p.isBeingDismissed {
            if p.modalPresentationStyle == .fullScreen || p.modalPresentationCapturesStatusBarAppearance { decider = p }
            next = p.presentedViewController
        }
        return decider
    }

    override var prefersStatusBarHidden: Bool {
        var vc = decider
        while let child = vc?.childForStatusBarHidden { vc = child }
        return vc?.prefersStatusBarHidden ?? false
    }

    override var preferredStatusBarStyle: UIStatusBarStyle {
        var vc = decider
        while let child = vc?.childForStatusBarStyle { vc = child }
        return vc?.preferredStatusBarStyle ?? .default
    }
    #endif
}

/// A toast window (`ToastWindow`, no link pill) over the regular-width tabs (iPad and iPhone
/// Duo open; `RootView`). In `RootView`'s overlay their toasts were drawn under every cover and sheet: Saved to Photos
/// from the image viewer and the share card never showed (#1492).
struct ToastWindowHook: UIViewRepresentable {
    #if os(iOS)
    static func refreshStatusBar(for shell: UIWindow) {
        for window in shell.windowScene?.windows ?? [] {
            if let host = window.rootViewController as? ToastWindowHost, host.shell === shell {
                host.setNeedsStatusBarAppearanceUpdate()
            }
        }
    }
    #endif

    func makeUIView(context: Context) -> Host {
        let v = Host()
        v.isUserInteractionEnabled = false
        v.isAccessibilityElement = false
        return v
    }

    func updateUIView(_ v: Host, context: Context) {}

    static func dismantleUIView(_ v: Host, coordinator: ()) {
        v.toasts?.close()
    }

    final class Host: UIView {
        private(set) var toasts: ToastWindow?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            // Out of its window while a full-screen cover is up: the toast window stays, it is there for that.
            guard let window, toasts?.over !== window else { return }
            toasts?.close()
            toasts = ToastWindow(over: window, notices: nil)
        }
    }
}

/// Top clearance calculation for the floating toast window (`ToastWindowRoot`, #22225).
enum ToastWindowLayout {
    /// When system bars run horizontally across the top, reserve `ShellNavigationClearance` so toasts sit below top
    /// navigation buttons; when bars run down the side (iPhone Duo outer display / open landscape), the top edge has
    /// no horizontal bar to clear, so use `Theme.Space.s`.
    static func topPadding(size: DynamicTypeSize, verticalBars: Bool) -> CGFloat {
        verticalBars ? Theme.Space.s : ShellNavigationClearance.needed(at: size)
    }
}

/// The toast window's content: the hub's link (when it is not reached) and the app's toast just below the top bars, in
/// the app's text size and look. Right under the status bar it lay on the switch (Assistant / Agents unreadable while it
/// showed) and on the drawer's title and search. Where a page in front asks (the Inbox list, `ToastDock`), the toast sits
/// at the bottom of its column instead, above its search field; the link's pill stays at the top.
private struct ToastWindowRoot: View {
    @Environment(\.dynamicTypeSize) private var systemTypeSize
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let model: AppModel
    let notices: ShellNotices?
    /// The window it lies over (`ToastWindow.over`), where a page may ask for the toast at its bottom.
    let over: () -> UIWindow?
    let onActionFrame: (CGRect) -> Void
    /// The part of the window the toast may use (its safe area), in the window's coordinates.
    @State private var area = CGRect.zero
    @State private var place = ToastPlace()
    /// Edge where iOS presents bars vertically (iPhone Duo); nil when horizontal across the top.
    @State private var barEdge: HorizontalEdge?

    private struct Placing: Equatable {
        var toast: UUID?
        var dock: ToastDock.Spot?
    }

    var body: some View {
        let size = Theme.interfaceTypeSize(model.textSize.applied(to: systemTypeSize))
        let toast = model.toast?.id
        let dock = over().flatMap { ToastDock.shared.spot(over: $0) }?.fitted(in: area)
        let spot = place.place(toast, dock: dock)
        // A new toast starts at its own dock. Only a visible toast follows a moving dock.
        let followsDock = !reduceMotion && toast != nil && toast == place.toast
        VStack(spacing: Theme.Space.s) {
            if let phase = notices?.pill {
                ShellLinkPill(phase: phase)
                    .accessibilityIdentifier("shell-connection")
                    .transition(.opacity.combined(with: .scale(scale: 0.92)))
            }
            if spot != nil { Spacer(minLength: Theme.Space.flush) }
            // One overlay wherever it sits, so its timer and VoiceOver's hold go on as it moves.
            ToastOverlay(tapToDismiss: false, edge: spot == nil ? .top : .bottom, onActionFrame: onActionFrame)
                .padding(.leading, spot.map { $0.minX - area.minX } ?? Theme.Space.flush)
                .padding(.trailing, spot.map { area.maxX - $0.maxX } ?? Theme.Space.flush)
                .padding(.bottom, spot.map { area.maxY - $0.bottom + Theme.Space.s } ?? Theme.Space.flush)
        }
            .animation(Theme.Motion.standard, value: notices?.pill)
            .animation(followsDock ? Theme.Motion.state : nil, value: spot)
            .padding(.top, ToastWindowLayout.topPadding(size: size, verticalBars: barEdge != nil))
            .readsVerticalBarEdge($barEdge)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            // Its own window's space: the root fills the toast window, which no page's scroll or slide moves (only a turn,
            // the keyboard or the call bar's room), and it sets the toast's paddings, never its own frame.
            .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { area = $0 } // perf-ok: the toast window's own root
            .onChange(of: Placing(toast: toast, dock: dock)) { _, now in place.update(now.toast, dock: now.dock) }
            .environment(model)
            .dynamicTypeSize(size)
            .buiTheme(.persona())
            .tint(Theme.accent)
    }
}

/// A view in a title that says the hub's link itself (`ConnectionLabel`): while it is on screen in front, the shell's
/// floating pill does not say it too. Outside the shell (iPad, Vision Pro) nothing.
private struct TitleSaysLink: ViewModifier {
    @Environment(\.shell) private var shell

    func body(content: Content) -> some View {
        content.onTabVisibility(appear: { shell?.notices.titleShowsLink(true) },
                                disappear: { shell?.notices.titleShowsLink(false) })
    }
}

extension View {
    /// This title says Waiting for Network / Connecting… / Updating… itself: the shell's pill keeps out of its way (`ShellNotices.pill`).
    func titleSaysLink() -> some View { modifier(TitleSaysLink()) }
}
