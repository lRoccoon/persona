import AppKit
import PersonaMacKit
import PersonaMacLoom

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    private var controller: AppController?
    private var loadingWindow: NSWindow?
    private var pendingURLs: [URL] = []

    func applicationDidFinishLaunching(_ notification: Notification) {
        let window = MainWindow.makeWindow()
        let content = NSView(frame: .zero)
        let progress = NSProgressIndicator(frame: .zero)
        progress.style = .spinning
        progress.isIndeterminate = true
        progress.isDisplayedWhenStopped = false
        progress.sizeToFit()
        let size = progress.frame.size
        progress.translatesAutoresizingMaskIntoConstraints = false
        content.addSubview(progress)
        NSLayoutConstraint.activate([
            progress.centerXAnchor.constraint(equalTo: content.centerXAnchor),
            progress.centerYAnchor.constraint(equalTo: content.centerYAnchor),
            progress.widthAnchor.constraint(equalToConstant: size.width),
            progress.heightAnchor.constraint(equalToConstant: size.height),
        ])
        window.contentView = content
        loadingWindow = window
        progress.startAnimation(nil)
        MainWindow.show(window)

        Task { @MainActor in
            do {
                defer { progress.stopAnimation(nil) }
                let profile = try await PersonaProfile.bundled()
                let controller = AppController(profile: profile, window: window)
                self.controller = controller
                loadingWindow = nil
                NSApp.mainMenu = MainMenu.make(controller: controller)
                controller.start()
                let urls = pendingURLs
                pendingURLs.removeAll()
                for url in urls { controller.handle(url: url) }
            } catch {
                let alert = NSAlert()
                alert.messageText = "Persona"
                alert.informativeText = String(describing: error)
                alert.runModal()
                NSApp.terminate(nil)
            }
        }
    }

    func application(_ application: NSApplication, open urls: [URL]) {
        for url in urls where url.scheme?.lowercased() == "persona" {
            if let controller { controller.handle(url: url) }
            else { pendingURLs.append(url) }
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        if let controller { controller.window.show() }
        else if let loadingWindow { MainWindow.show(loadingWindow) }
        return true
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }
}
