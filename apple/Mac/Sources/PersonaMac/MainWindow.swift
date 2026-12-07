import AppKit
import LoomCore
import LoomUI
import PersonaMacKit

/// The main window: the sidebar screen on the left, the current route's screen on the right.
@MainActor
final class MainWindow: NSObject, NSWindowDelegate {
    private unowned let controller: AppController
    private let window: NSWindow
    private let split = NSSplitViewController()
    private let sidebarItem: NSSplitViewItem
    private let detail = NSViewController()
    private var sidebar: HostedScreen?
    private var current: HostedScreen?
    private(set) var currentRoute: AppRoute = .persona
    private var appearanceObservation: NSKeyValueObservation?

    static func makeWindow() -> NSWindow {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1100, height: 720),
                              styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
                              backing: .buffered, defer: false)
        window.title = "Persona"
        window.setFrameAutosaveName("PersonaMain")
        window.isReleasedWhenClosed = false
        window.center()
        return window
    }

    init(controller: AppController, window: NSWindow) {
        self.controller = controller
        self.window = window
        let side = NSViewController()
        side.view = NSView(frame: NSRect(x: 0, y: 0, width: 220, height: 720))
        sidebarItem = NSSplitViewItem(sidebarWithViewController: side)
        sidebarItem.minimumThickness = 200
        sidebarItem.maximumThickness = 280
        detail.view = NSView(frame: NSRect(x: 0, y: 0, width: 880, height: 720))
        super.init()
        split.addSplitViewItem(sidebarItem)
        split.addSplitViewItem(NSSplitViewItem(viewController: detail))
        window.contentViewController = split
        window.delegate = self
        if let screen = HostedScreen.make("sidebar", controller: controller) {
            sidebar = screen
            embed(screen.view, in: side.view)
            screen.view.onEmit = { [weak self] name, args in
                if name == "navigate", let route = args.first?.asString { self?.controller.navigate(routeName: route) }
            }
        }
        appearanceObservation = NSApp.observe(\.effectiveAppearance) { [weak self] _, _ in
            Task { @MainActor in
                self?.sidebar?.followAppearance()
                self?.current?.followAppearance()
            }
        }
    }

    private func embed(_ view: NSView, in host: NSView) {
        host.subviews.forEach { $0.removeFromSuperview() }
        view.frame = host.bounds
        view.autoresizingMask = [.width, .height]
        host.addSubview(view)
    }

    func show() { Self.show(window) }

    static func show(_ window: NSWindow) {
        NSApp.setActivationPolicy(.regular)
        window.makeKeyAndOrderFront(nil)
        NSApp.activate()
    }

    func showSetup(link: String = "") {
        sidebarItem.isCollapsed = true
        guard let screen = HostedScreen.make("setup", controller: controller, state: link.isEmpty ? [:] : ["link": .string(link)]) else { return }
        replace(with: screen)
        currentRoute = AppRoute(name: "setup", path: "/")
    }

    func show(route: AppRoute) {
        sidebarItem.isCollapsed = false
        guard let screen = HostedScreen.make(route.name, controller: controller, state: ["params": HostedScreen.params(route.params)]) else {
            controller.openWeb(path: route.path)
            return
        }
        replace(with: screen)
        currentRoute = route
        let sidebarName = AppController.paths.keys.contains(route.name) ? route.name : (route.name == "session" ? "agent-list" : route.name)
        sidebar?.set("current", .string(sidebarName))
        screen.view.onEmit = { [weak self] name, args in
            if name == "open", args.count >= 2, let mid = args[0].asString, let sid = args[1].asString {
                self?.controller.open(path: AppRoute.sessionPath(machineID: mid, sessionID: sid))
            }
        }
    }

    private func replace(with screen: HostedScreen) {
        controller.unwatchSession() // the screen that watched a session is going; the new one watches its own
        current = screen
        embed(screen.view, in: detail.view)
        screen.appear()
    }

    func deliver(type: String, event: Value) { current?.deliver(type: type, event: event) }

    func linkChanged(_ name: String) { sidebar?.set("link", .string(name)) }

    func needsYouChanged(_ n: Int) { sidebar?.set("needsYou", .int(n)) }

    func reload() { current?.appear() }

    func focusSearch() { _ = current?.view.handle("search") }

    func toggleSidebar() { sidebarItem.animator().isCollapsed.toggle() }

    // Closing keeps Persona in the menu bar when the user asked for it.
    func windowShouldClose(_ sender: NSWindow) -> Bool {
        if controller.settings.closeToMenuBar {
            window.orderOut(nil)
            NSApp.setActivationPolicy(.accessory)
            return false
        }
        return true
    }
}
