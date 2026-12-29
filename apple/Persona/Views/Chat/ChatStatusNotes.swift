import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

/// The model request Claude is retrying now, above the composer. Its plain reason leads; the observed error stays as
/// secondary detail. Ordinary work, a null live event, turn end and subscription cleanup leave no note behind.
struct SessionLiveRetryNote: View {
    let key: SessionKey
    @Environment(AppModel.self) private var model

    var body: some View {
        if let retry = model.liveRetry(key) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.retry).font(Theme.Font.labelStrong).foregroundStyle(Theme.cautionText)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(retry.attemptText).font(Theme.Font.secondaryStrong).foregroundStyle(Theme.cautionText)
                    if retry.maxAttempts != nil {
                        Text(retry.error.reason).font(Theme.Font.secondary)
                    }
                    Text(retry.error.raw).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(2)
                        .textSelection(.enabled)
                }
                Spacer(minLength: 0)
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .surface(in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("chat.model-retry")
        }
    }
}

/// Claude's suggested next message over the composer: a tap puts it in the box to edit, Send Now (long press) sends it.
/// A session Persona is still starting (node/starting.go): what is sent now waits and goes in once it is ready. Or why
/// it did not start.
struct StartingNote: View {
    var error: String?
    var agent: String
    /// The node refused the start with a code (`Session.startErrorCode`, #1642): `error` is the hub's whole sentence in
    /// the user's language, its remedy last, shown in full under Didn't Start rather than cut after three lines.
    var coded = false

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            if let error, coded {
                ThemedIcon(Theme.Icon.errorFilled).font(Theme.Font.labelStrong).foregroundStyle(Theme.danger)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text("Didn't Start").font(Theme.Font.secondaryStrong).lineLimit(1)
                    Text(error).font(Theme.Font.secondary).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
            } else if let error {
                ThemedIcon(Theme.Icon.errorFilled).font(Theme.Font.labelStrong).foregroundStyle(Theme.danger)
                Text("Didn't start: \(error) [Chat View 38dec8]").font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(3)
            } else {
                ProgressView().controlSize(.mini)
                Text("Starting \(agent). Your message will be sent once it's ready.").font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(2)
            }
            Spacer(minLength: 0)
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .surface(in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("chat.starting")
    }
}

/// Why a session waits for the user, in its host's words (a botmux attention), with its Feishu topic one tap away.
/// Under it, the AskUserQuestion it waits on, read-only (#5889), when no card can answer it: a dialog only its computer
/// can answer still says here what it asks.
struct AttentionNote: View {
    var reason: String
    var link: URL?
    /// The chat whose open question it lists; read here, so only the note follows the chat's items (P5).
    var key: SessionKey? = nil
    @Environment(AppModel.self) private var model

    var body: some View {
        // A question a card can answer is listed there, not here too (#5937).
        let questions = key.flatMap {
            model.interactions(for: $0).isEmpty ? AskUserAnswers.pending(model.chat($0).items) : nil
        } ?? []
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.needsYou).font(Theme.Font.labelStrong).foregroundStyle(StatusPalette.needsYou.text)
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                Text(reason).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(3)
                ForEach(Array(questions.enumerated()), id: \.offset) { _, q in
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Text(q.question).font(Theme.Font.captionMedium)
                        ForEach(Array(q.options.enumerated()), id: \.offset) { _, label in AskUserDetail.choice(label, picked: false) }
                    }
                    .accessibilityElement(children: .combine)
                    .accessibilityIdentifier("chat.attention.question")
                }
            }
            Spacer(minLength: 0)
            if let link { FeishuLink(url: link).font(Theme.Font.secondaryStrong) }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .surface(in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.attention")
    }
}

/// The session is live in other engine hosts too (#2576, #17056): its own host owns it, and messages go there only. The
/// web's `ConflictNote`, the hosts by name.
struct AlsoOpenNote: View {
    var hosts: [String]

    static func text(_ hosts: [String]) -> String {
        let names = hosts.map(MachineEngine.displayName).formatted(.list(type: .and))
        return String(localized: "Also open in \(names): messages go here only", comment: "A session live in two engines: the others, and that messages go to this one")
    }

    var body: some View {
        NoticeBanner(text: Self.text(hosts), tone: .caution, lineLimit: 2)
            .accessibilityIdentifier("chat.alsoOpen")
    }
}

/// What the post-resolution offer watches (#4348): the open chat and its pending-card ids together. An in-place chat
/// switch changes the key and ids in one value, so that transition can be told apart from the same chat's last card
/// disappearing without relying on the order of separate `onChange` modifiers in the same transaction.
struct NextNeedsYouTrigger: Equatable {
    let key: SessionKey
    let ids: [String]
}

/// After this chat's card was answered, the next conversation that needs you: one tap goes there, nothing jumps by
/// itself (#4348). Same caution look as `AttentionNote`; it goes when this chat asks again or the other one stops.
struct NextNeedsYouStrip: View {
    var title: String
    var open: () -> Void

    var body: some View {
        Button(action: open) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.needsYou).font(Theme.Font.labelStrong).foregroundStyle(StatusPalette.needsYou.text)
                Text("Next Needing You").font(Theme.Font.secondaryStrong).foregroundStyle(Color.primary).lineLimit(1)
                Text(title).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(1).truncationMode(.tail)
                Spacer(minLength: 0)
                ThemedIcon(Theme.Icon.forward).font(Theme.Font.label).foregroundStyle(.secondary)
            }
            .padding(.horizontal, Theme.Space.m).padding(.vertical, Theme.Space.s)
            .surface(interactive: true, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .contentShape(.rect(cornerRadius: Theme.Radius.card))
        }
        .buttonStyle(.plain).accessibilityElement(children: .combine).accessibilityIdentifier("chat.nextNeedsYou")
    }
}

/// Its host stopped the last turn on an error it will not retry by itself (a botmux notice): what went wrong, a retry
/// (a message to go on, delivered by the host) and its Feishu topic. Not a wait for the user: no 「需要你」.
struct FailureNote: View {
    var reason: String
    var link: URL?
    var retry: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.errorFilled).font(Theme.Font.labelStrong).foregroundStyle(Theme.danger)
                Text(Session.failureText(reason)).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(3)
                Spacer(minLength: 0)
            }
            HStack(spacing: Theme.Space.m) {
                Button(action: retry) { Label("Retry [Components b8784c]", systemImage: Theme.Icon.retry).lineLimit(1) }
                    .font(Theme.Font.secondaryStrong)
                    .accessibilityIdentifier("chat.failure.retry")
                if let link { FeishuLink(url: link).font(Theme.Font.secondaryStrong) }
                Spacer(minLength: 0)
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .surface(in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.failure")
    }

}

/// Open in Lark: the system opens it (Feishu takes its own links), not the chat's in-app web sheet.
struct FeishuLink: View {
    var url: URL

    var body: some View {
        Link(destination: url) { Label("Open in Lark [Chat View aa5c01]", systemImage: Theme.Icon.openExternal).lineLimit(1) }
            .environment(\.openURL, OpenURLAction { _ in .systemAction })
            .accessibilityIdentifier("chat.openFeishu")
    }
}

struct SuggestionPill: View {
    var text: String
    var risky: Bool = false
    var fill: () -> Void
    var send: () -> Void

    /// One policy for every direct-send affordance. The frozen Mac and unverified visionOS keep their existing behavior.
    var directSend: (() -> Void)? {
        #if os(iOS)
        return risky ? nil : send
        #else
        return send
        #endif
    }

    var body: some View {
        Button {
            Haptics.tap()
            fill()
        } label: {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.ai).font(Theme.Font.labelStrong).foregroundStyle(Theme.ai)
                Text(text).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(1).truncationMode(.tail)
                Spacer(minLength: 4)
                Text("Use").font(Theme.Font.labelStrong).foregroundStyle(Theme.accent).lineLimit(1).fixedSize()
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .surface(tint: Theme.ai.opacity(0.06), interactive: true, in: .capsule)
            .contentShape(.capsule)
        }
        .buttonStyle(.plain)
        .contextMenu {
            if let directSend {
                Button { Haptics.success(); directSend() } label: { Label("Send Now", systemImage: "arrow.up.circle") }
            }
            Button(action: fill) { Label("Fill In", systemImage: Theme.Icon.insert) }
        } preview: {
            Text(text).font(Theme.Font.body).padding(Theme.Space.l).frame(maxWidth: 320, alignment: .leading)
        }
        .accessibilityLabel("Claude suggests: \(text)")
        .modifier(SuggestionAccessibility(send: directSend))
    }
}

/// Risky suggestions have no direct-send accessibility action and do not advertise one. Safe suggestions keep both.
private struct SuggestionAccessibility: ViewModifier {
    var send: (() -> Void)?

    @ViewBuilder func body(content: Content) -> some View {
        if let send {
            content
                .accessibilityHint("Fills the input box. Touch and hold to send right away.")
                .accessibilityAction(named: "Send Now", send)
        } else {
            content.accessibilityHint("Fills the input box.")
        }
    }
}

extension UIImage {
    /// Nonisolated: a scan's PDF is drawn off the main actor (`DocumentScanner.pdf`, #3720).
    nonisolated func scaledDown(maxSide: CGFloat) -> UIImage {
        let side = max(size.width, size.height)
        guard side > maxSide else { return self }
        let scale = maxSide / side
        let target = CGSize(width: size.width * scale, height: size.height * scale)
        // One pixel a point: at the screen's scale (the renderer's default) 1600 came out 4800 px on a phone, three
        // times the side meant, nine times the memory, in the composer until sent (#2626) and in the message.
        let format = UIGraphicsImageRendererFormat.default()
        format.scale = 1
        return UIGraphicsImageRenderer(size: target, format: format).image { _ in draw(in: CGRect(origin: .zero, size: target)) }
    }
}

struct StoppedAgentResumeStatusNote: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey

    var body: some View {
        #if os(iOS)
        if model.isResumingStoppedAgent(key) {
            HStack(spacing: Theme.Space.s) {
                ProgressView().controlSize(.small)
                Text("Resuming…")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("chat.stopped.resuming")
        } else if let error = model.stoppedAgentResumeError(key) {
            Text(error)
                .font(Theme.Font.caption)
                .foregroundStyle(Theme.danger)
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityIdentifier("chat.stopped.resumeError")
        }
        #endif
    }
}

/// Above a stopped Agent's composer (#4754, docs/integrations/engines.md「Agents run in a terminal」): it takes no messages;
/// its terminal page shows the shell it left and offers Resume, the one way it runs again. Resume Session here opens that
/// page and resumes it there (#5521), as the web's line does; the words go above the two buttons, which stay on one line.
struct StoppedAgentBar: View {
#if os(iOS)
    var session: Session
    var coordinator: CodexTakeoverCoordinator
#endif
    var openTerminal: () -> Void
#if os(iOS)
    var resume: (() -> Void)?
    var onSession: (Session) -> Void
#endif

    var body: some View {
        Group {
#if os(iOS)
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                HStack(spacing: Theme.Space.s) {
                    note
                    CodexTakeoverControl(session: session, coordinator: coordinator, onSession: onSession)
                }
                if let resume {
                    HStack(spacing: Theme.Space.s) {
                        terminal
                        Button(action: resume) {
                            Label("Resume Session", systemImage: Theme.Icon.resume).font(Theme.Font.labelStrong).lineLimit(1)
                        }
                        .themedButton(prominent: true)
                        .accessibilityIdentifier("chat.stopped.resume")
                    }
                } else {
                    HStack { Spacer(minLength: 0); terminal }
                }
            }
#else
            HStack(spacing: Theme.Space.s) {
                note
                terminal
            }
#endif
        }
        .accessibilityElement(children: .contain)
    }

    private var note: some View {
        Text("This Agent has stopped. Its conversation and terminal stay; it doesn't take messages.")
            .font(Theme.Font.caption).foregroundStyle(.secondary)
            .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var terminal: some View {
        Button(action: openTerminal) {
            Label("Terminal", systemImage: Theme.Icon.terminal).font(Theme.Font.labelStrong).lineLimit(1)
        }
        .themedButton()
        .accessibilityIdentifier("chat.stopped.terminal")
    }
}

/// The line over the composer of an Agent whose chat Persona cannot draw (`Session.isTerminalOnly`, #6170): what it is and
/// the terminal, which is its view.
struct TerminalOnlyBar: View {
    var openTerminal: () -> Void

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            Text("Persona can't show it as a chat. Its terminal shows what it is doing.")
                .font(Theme.Font.caption).foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, alignment: .leading)
            Button(action: openTerminal) {
                Label("Terminal", systemImage: Theme.Icon.terminal).font(Theme.Font.labelStrong).lineLimit(1)
            }
            .themedButton(prominent: true)
            .accessibilityIdentifier("chat.terminalOnly.terminal")
        }
        .accessibilityElement(children: .contain)
    }
}

/// System camera for "Take Photo" in the composer.
struct CameraPicker: UIViewControllerRepresentable {
    /// Whether this device has a camera to take a picture with (Apple Vision Pro does not lend its cameras to apps).
    static var isAvailable: Bool {
        #if os(visionOS)
        false
        #else
        #if DEBUG
        // Simulator screenshots: `-showCameraRows YES` lists Take Photo as a phone does (the simulator has no camera to open).
        if UserDefaults.standard.bool(forKey: "showCameraRows") { return true }
        #endif
        return UIImagePickerController.isSourceTypeAvailable(.camera)
        #endif
    }

    var onImage: (UIImage) -> Void
    @Environment(\.dismiss) private var dismiss

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    func makeUIViewController(context: Context) -> UIImagePickerController {
        let vc = UIImagePickerController()
        #if !os(visionOS) // never shown there: `isAvailable` is false
        vc.sourceType = .camera
        #endif
        vc.delegate = context.coordinator
        return vc
    }

    func updateUIViewController(_ vc: UIImagePickerController, context: Context) {}

    final class Coordinator: NSObject, UIImagePickerControllerDelegate, UINavigationControllerDelegate {
        let parent: CameraPicker
        init(_ parent: CameraPicker) { self.parent = parent }

        func imagePickerController(_ picker: UIImagePickerController, didFinishPickingMediaWithInfo info: [UIImagePickerController.InfoKey: Any]) {
            if let img = info[.originalImage] as? UIImage { parent.onImage(img) }
            parent.dismiss()
        }

        func imagePickerControllerDidCancel(_ picker: UIImagePickerController) { parent.dismiss() }
    }
}

/// The footer of an archived Agent's transcript.
struct ArchivedAgentNotice: View {
    @Environment(AppModel.self) private var model
    @State private var restoring = false
    let session: Session

    var body: some View {
        NoticeBanner(text: String(localized: "Archived") + "\n" + session.archiveSourceLabel,
                     tone: .neutral, symbol: Theme.Icon.archive, lineLimit: nil) {
            Button {
                restoring = true
                Task {
                    await model.restoreArchivedAgent(session.key)
                    restoring = false
                }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    if restoring { ProgressView() }
                    Text("Restore").lineLimit(1)
                }
                .scaledFrame(minHeight: Theme.Size.tapTarget)
            }
            .disabled(restoring)
            .accessibilityIdentifier("archived-agent-restore")
        }
        .accessibilityIdentifier("archived-agent-notice")
    }
}

/// Unified Session Overview wrapper retaining the `SessionInfoSheet` type name for existing call sites (e.g.
/// `AssistantTopBar`), ordered **Environment → Context → Subagents → Background tasks** (#27, #14322).
struct SessionInfoSheet: View {
    let key: SessionKey
    var session: Session?
    /// Opened from the Persona tab, where the conversation may not be in the fleet's list yet (`session` is nil then).
    var assistant = false
    @State private var endedExpanded = false

    var body: some View {
        NavigationStack {
            SessionOverviewSheet(
                key: key,
                session: session,
                assistant: assistant,
                endedExpanded: $endedExpanded
            )
        }
    }

    /// "1.25K tokens": the count as the Machines page and the web write it (TokenFormat), with a localized unit (#9205).
    static func tokens(_ n: Int) -> String { String(localized: "\(TokenFormat.count(n)) tokens") }
}
