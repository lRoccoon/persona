import AppKit
import ApplicationServices
import AVFoundation
import Carbon.HIToolbox
import LoomCore
import PersonaMacKit
import Speech

/// System-wide dictation: hold the dictation key in any app, speak, release, and the transcript is pasted into the
/// focused field (or left on the pasteboard). Speech is recognized on this Mac only; nothing is sent to the hub.
///
/// - The key is watched with NSEvent global and local monitors (`flagsChanged`, `keyDown`), no event tap.
/// - Recognition uses `SFSpeechRecognizer` with `requiresOnDeviceRecognition`; a language without an on-device
///   model fails with `on_device_unavailable` instead of falling back to Apple's servers.
/// - Pasting needs Accessibility. Without it, or with pasting off, the transcript stays on the pasteboard.
/// - A password field (secure subrole, or secure keyboard entry on) gets nothing, and the pasteboard is untouched.
@MainActor
final class DictationController {
    private unowned let controller: AppController
    private let hud: DictationHUD
    private var trigger = DictationTrigger()
    private var monitors: [Any] = []
    private var session: SpeechSession?
    private var phase: DictationPhase = .idle
    private var hideWork: DispatchWorkItem?
    private let clipboard = DictationClipboard(board: SystemPasteboard())

    init(controller: AppController) {
        self.controller = controller
        hud = DictationHUD(controller: controller)
    }

    /// Follows the settings: installs or removes the key monitors and picks the key.
    func apply(_ settings: MacSettings) {
        trigger.key = settings.dictationKey
        if settings.dictation { install() } else { uninstall() }
    }

    private func install() {
        guard monitors.isEmpty else { return }
        let mask: NSEvent.EventTypeMask = [.flagsChanged, .keyDown]
        if let global = NSEvent.addGlobalMonitorForEvents(matching: mask, handler: { [weak self] event in
            MainActor.assumeIsolated { self?.handle(event) }
        }) {
            monitors.append(global)
        }
        if let local = NSEvent.addLocalMonitorForEvents(matching: mask, handler: { [weak self] event in
            MainActor.assumeIsolated { self?.handle(event) }
            return event
        }) {
            monitors.append(local)
        }
    }

    private func uninstall() {
        for monitor in monitors { NSEvent.removeMonitor(monitor) }
        monitors = []
        if trigger.reset() == .cancel { cancel() }
    }

    private func handle(_ event: NSEvent) {
        let decision: DictationTrigger.Decision?
        switch event.type {
        case .flagsChanged:
            decision = trigger.flagsChanged(keyCode: event.keyCode, flags: event.modifierFlags.rawValue, at: Date())
        case .keyDown:
            decision = trigger.keyDown()
        default:
            decision = nil
        }
        switch decision {
        case .start?: start()
        case .stop?: stop()
        case .cancel?: cancel()
        case nil: break
        }
    }

    // MARK: Listening

    private func start() {
        session?.cancel()
        let locale = controller.settings.dictationLanguage.localeIdentifier(preferred: Locale.preferredLanguages)
        let session = SpeechSession(localeIdentifier: locale)
        session.onPartial = { [weak self] text in
            MainActor.assumeIsolated {
                guard let self, case .listening = self.phase else { return }
                self.show(.listening(partial: text))
            }
        }
        self.session = session
        show(.listening(partial: ""))
        Task { @MainActor in
            do {
                try await session.start()
            } catch {
                guard self.session === session else { return }
                self.session = nil
                self.finish(.failed(code: (error as? DictationError ?? .audio).rawValue))
            }
        }
    }

    private func stop() {
        guard let session else { return }
        show(.finishing)
        Task { @MainActor in
            let text: String
            do {
                text = try await session.finish()
            } catch {
                guard self.session === session else { return }
                self.session = nil
                self.finish(.failed(code: (error as? DictationError ?? .recognition).rawValue))
                return
            }
            guard self.session === session else { return }
            self.session = nil
            self.insert(text)
        }
    }

    private func cancel() {
        session?.cancel()
        session = nil
        show(.idle)
    }

    // MARK: Inserting

    private func insert(_ text: String) {
        let trusted = AXIsProcessTrusted()
        let plan = DictationInsertion.plan(text: text, focus: FocusedElement.kind(trusted: trusted),
                                           accessibilityTrusted: trusted, pasteEnabled: controller.settings.dictationPaste)
        switch plan {
        case .paste:
            clipboard.put(text)
            Keystroke.paste()
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.6) { [clipboard] in clipboard.restore() }
        case .copy:
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(text, forType: .string)
        case .skipSecure, .nothing:
            break
        }
        finish(.done(plan))
    }

    private func finish(_ phase: DictationPhase) {
        show(phase)
        let work = DispatchWorkItem { [weak self] in
            MainActor.assumeIsolated { self?.show(.idle) }
        }
        hideWork = work
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.6, execute: work)
    }

    private func show(_ phase: DictationPhase) {
        hideWork?.cancel()
        hideWork = nil
        self.phase = phase
        hud.show(phase)
    }

    // MARK: Permissions, for Settings

    /// `microphone` and `speech` are granted / denied / undetermined; `accessibility` is a Bool.
    static func permissions() -> Value {
        let microphone: String
        switch AVCaptureDevice.authorizationStatus(for: .audio) {
        case .authorized: microphone = "granted"
        case .notDetermined: microphone = "undetermined"
        default: microphone = "denied"
        }
        let speech: String
        switch SFSpeechRecognizer.authorizationStatus() {
        case .authorized: speech = "granted"
        case .notDetermined: speech = "undetermined"
        default: speech = "denied"
        }
        return .record(["microphone": .string(microphone), "speech": .string(speech), "accessibility": .bool(AXIsProcessTrusted())])
    }

    /// Asks for one permission: the system prompt when it has not been asked yet, else the System Settings pane.
    static func request(_ kind: String) async {
        switch kind {
        case "microphone":
            if AVCaptureDevice.authorizationStatus(for: .audio) == .notDetermined {
                _ = await AVCaptureDevice.requestAccess(for: .audio)
            } else {
                openPrivacyPane("Privacy_Microphone")
            }
        case "speech":
            if SFSpeechRecognizer.authorizationStatus() == .notDetermined {
                await SpeechAuthorization.request()
            } else {
                openPrivacyPane("Privacy_SpeechRecognition")
            }
        case "accessibility":
            let options = ["AXTrustedCheckOptionPrompt": true] as CFDictionary
            if !AXIsProcessTrustedWithOptions(options) { openPrivacyPane("Privacy_Accessibility") }
        default:
            break
        }
    }

    private static func openPrivacyPane(_ anchor: String) {
        guard let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?\(anchor)") else { return }
        NSWorkspace.shared.open(url)
    }
}

/// One utterance: the microphone into an on-device recognition request.
@MainActor
final class SpeechSession {
    private let localeIdentifier: String
    private let engine = AVAudioEngine()
    private var request: SFSpeechAudioBufferRecognitionRequest?
    private var task: SFSpeechRecognitionTask?
    private var latest = ""
    private var finished: CheckedContinuation<String, Error>?
    private var done = false
    var onPartial: ((String) -> Void)?

    init(localeIdentifier: String) {
        self.localeIdentifier = localeIdentifier
    }

    func start() async throws {
        guard await Self.authorized() else {
            throw AVCaptureDevice.authorizationStatus(for: .audio) == .authorized ? DictationError.speechDenied : DictationError.microphoneDenied
        }
        guard let recognizer = SFSpeechRecognizer(locale: Locale(identifier: localeIdentifier)), recognizer.isAvailable else {
            throw DictationError.recognizerUnavailable
        }
        guard recognizer.supportsOnDeviceRecognition else { throw DictationError.onDeviceUnavailable }
        guard !done else { return }
        let request = SFSpeechAudioBufferRecognitionRequest()
        request.requiresOnDeviceRecognition = true
        request.shouldReportPartialResults = true
        request.addsPunctuation = true
        self.request = request
        let input = engine.inputNode
        let format = input.outputFormat(forBus: 0)
        guard format.sampleRate > 0 else { throw DictationError.audio }
        input.installTap(onBus: 0, bufferSize: 1024, format: format, block: Self.feeding(request))
        engine.prepare()
        do { try engine.start() } catch { throw DictationError.audio }
        task = recognizer.recognitionTask(with: request, resultHandler: Self.results { [weak self] text, isFinal, failed in
            self?.received(text: text, isFinal: isFinal, failed: failed)
        })
    }

    /// Stops the microphone and waits (up to two seconds) for the final transcript.
    func finish() async throws -> String {
        stopAudio()
        request?.endAudio()
        if done || task == nil { return latest }
        return try await withCheckedThrowingContinuation { continuation in
            finished = continuation
            DispatchQueue.main.asyncAfter(deadline: .now() + 2) { [weak self] in
                MainActor.assumeIsolated { self?.complete() }
            }
        }
    }

    func cancel() {
        done = true
        stopAudio()
        task?.cancel()
        task = nil
        finished?.resume(throwing: CancellationError())
        finished = nil
    }

    private func received(text: String?, isFinal: Bool, failed: Bool) {
        if let text { latest = text; onPartial?(text) }
        if isFinal || failed { complete() }
    }

    private func complete() {
        done = true
        task = nil
        finished?.resume(returning: latest)
        finished = nil
    }

    private func stopAudio() {
        guard engine.isRunning else { return }
        engine.stop()
        engine.inputNode.removeTap(onBus: 0)
    }

    // The audio tap and the recognizer call back on their own threads, so their closures are made outside the main
    // actor and hop to the main queue themselves.
    nonisolated private static func feeding(_ request: SFSpeechAudioBufferRecognitionRequest) -> AVAudioNodeTapBlock {
        { buffer, _ in request.append(buffer) }
    }

    nonisolated private static func results(_ deliver: @escaping @MainActor (String?, Bool, Bool) -> Void)
        -> (SFSpeechRecognitionResult?, Error?) -> Void {
        { result, error in
            let text = result?.bestTranscription.formattedString
            let isFinal = result?.isFinal ?? false
            let failed = error != nil
            DispatchQueue.main.async { MainActor.assumeIsolated { deliver(text, isFinal, failed) } }
        }
    }

    private static func authorized() async -> Bool {
        if AVCaptureDevice.authorizationStatus(for: .audio) == .notDetermined { _ = await AVCaptureDevice.requestAccess(for: .audio) }
        guard AVCaptureDevice.authorizationStatus(for: .audio) == .authorized else { return false }
        if SFSpeechRecognizer.authorizationStatus() == .notDetermined {
            await SpeechAuthorization.request()
        }
        return SFSpeechRecognizer.authorizationStatus() == .authorized
    }
}

enum SpeechAuthorization {
    /// Shows the speech recognition prompt and returns when it is answered.
    nonisolated static func request() async {
        await withCheckedContinuation { (done: CheckedContinuation<Void, Never>) in
            // The system calls this on a background queue: @Sendable, so it never takes the caller's actor (#24779).
            SFSpeechRecognizer.requestAuthorization { @Sendable _ in done.resume() }
        }
    }
}

/// What has keyboard focus, through Accessibility.
enum FocusedElement {
    static func kind(trusted: Bool) -> DictationFocus {
        if IsSecureEventInputEnabled() { return .secure }
        guard trusted else { return .unknown }
        let system = AXUIElementCreateSystemWide()
        var focused: CFTypeRef?
        guard AXUIElementCopyAttributeValue(system, kAXFocusedUIElementAttribute as CFString, &focused) == .success,
              let focused, CFGetTypeID(focused) == AXUIElementGetTypeID() else { return .unknown }
        let element = focused as! AXUIElement
        if string(element, kAXSubroleAttribute) == kAXSecureTextFieldSubrole { return .secure }
        let role = string(element, kAXRoleAttribute)
        return [kAXTextFieldRole, kAXTextAreaRole, kAXComboBoxRole, "AXSearchField"].contains(role ?? "") ? .text : .unknown
    }

    private static func string(_ element: AXUIElement, _ attribute: String) -> String? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, attribute as CFString, &value) == .success else { return nil }
        return value as? String
    }
}

/// ⌘V into the front app.
enum Keystroke {
    static func paste() {
        let source = CGEventSource(stateID: .combinedSessionState)
        let key = CGKeyCode(kVK_ANSI_V)
        for down in [true, false] {
            let event = CGEvent(keyboardEventSource: source, virtualKey: key, keyDown: down)
            event?.flags = .maskCommand
            event?.post(tap: .cghidEventTap)
        }
    }
}

/// `NSPasteboard.general` as a `DictationPasteboard`.
final class SystemPasteboard: DictationPasteboard {
    private let board = NSPasteboard.general

    var changeCount: Int { board.changeCount }

    func items() -> [[String: Data]] {
        (board.pasteboardItems ?? []).map { item in
            var types: [String: Data] = [:]
            for type in item.types { if let data = item.data(forType: type) { types[type.rawValue] = data } }
            return types
        }
    }

    func write(text: String, transient: Bool) {
        board.clearContents()
        let item = NSPasteboardItem()
        item.setString(text, forType: .string)
        if transient {
            for type in DictationClipboard.transientTypes { item.setData(Data(), forType: NSPasteboard.PasteboardType(type)) }
        }
        board.writeObjects([item])
    }

    func restore(_ items: [[String: Data]]) {
        board.clearContents()
        let restored = items.map { types -> NSPasteboardItem in
            let item = NSPasteboardItem()
            for (type, data) in types { item.setData(data, forType: NSPasteboard.PasteboardType(type)) }
            return item
        }
        if !restored.isEmpty { board.writeObjects(restored) }
    }
}

/// The small status panel at the bottom of the screen: listening with the words so far, then what happened.
/// It never becomes key, so the app being dictated into keeps focus.
@MainActor
final class DictationHUD {
    private unowned let controller: AppController
    private var panel: NSPanel?
    private var screen: HostedScreen?
    private let size = NSSize(width: 420, height: 96)

    init(controller: AppController) {
        self.controller = controller
    }

    func show(_ phase: DictationPhase) {
        guard phase.isVisible else { panel?.orderOut(nil); return }
        let panel = self.panel ?? makePanel()
        var text = ""
        var error = ""
        if case let .listening(partial) = phase { text = partial }
        if case let .failed(code) = phase { error = code }
        screen?.set("phase", .string(phase.name))
        screen?.set("text", .string(text))
        screen?.set("error", .string(error))
        if let display = NSScreen.main {
            let frame = display.visibleFrame
            panel.setFrame(NSRect(x: frame.midX - size.width / 2, y: frame.minY + 80, width: size.width, height: size.height), display: true)
        }
        panel.orderFrontRegardless()
    }

    private func makePanel() -> NSPanel {
        let panel = NSPanel(contentRect: NSRect(origin: .zero, size: size), styleMask: [.borderless, .nonactivatingPanel],
                            backing: .buffered, defer: false)
        panel.level = .statusBar
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = true
        panel.ignoresMouseEvents = true
        panel.collectionBehavior = [.canJoinAllSpaces, .stationary, .fullScreenAuxiliary, .ignoresCycle]
        panel.isReleasedWhenClosed = false
        if let screen = HostedScreen.make("dictation", controller: controller) {
            screen.view.frame = panel.contentView?.bounds ?? .zero
            screen.view.autoresizingMask = [.width, .height]
            panel.contentView?.addSubview(screen.view)
            self.screen = screen
        }
        self.panel = panel
        return panel
    }
}
