import SwiftUI
import PersonaWire

/// A stable card location is supplied by the owning assistant conversation, never inferred from model JSON.
nonisolated struct AssistantCardLocation: Hashable, Sendable {
    var key: String
    var scope: AssistantViewScope
}

extension EnvironmentValues {
    @Entry var assistantCardConversation: SessionKey? = nil
    /// The card is drawn in the Summary entry's tray (#25535, the pinned look of #23000), whose header and status line
    /// already say its title and status: on its first page it leaves out its title row and a leading section keyed
    /// `status`, and draws no card frame of its own; the shared components take the pinned look (`ExtensionSectionHead`,
    /// `ExtensionComponentRowLabel`, a button's `pinnedCardButton()`).
    @Entry var assistantCardPinned = false
}

/// A card's page without its leading section keyed `status`, the line the Summary tray says over it instead (#25535);
/// a `status` section anywhere else stays.
func withoutLeadingStatus(_ view: ExtensionView) -> ExtensionView {
    guard view.sections.first?.key == "status" else { return view }
    var v = view
    v.sections.removeFirst()
    return v
}

/// Hosts the shared Extension components, card-local navigation and one native confirmation.
struct InteractiveAssistantViewCard: View {
    var source: ExtensionView
    var version: Int64
    var complete: Bool
    var registered: Bool
    var location: AssistantCardLocation
    @State private var model: AssistantViewModel
    @State private var openedFile: FileRef?
    @State private var openedKnowledge: KBEntry?
    @State private var openedWeb: LinkTarget?
    @State private var compactExpanded = false
    @State private var fullscreenPresented = false
    @Environment(AppModel.self) private var app
    @Environment(\.openLink) private var openLink
    /// The conversation's stack: an Agent a card links to is pushed on it, with Back to the card (#12006).
    @Environment(\.pushInboxChat) private var pushChat
    @Environment(\.assistantCardPinned) private var inPinnedBar

    init(view: ExtensionView, version: Int64 = 1, complete: Bool = true, registered: Bool,
         location: AssistantCardLocation, deps: AssistantViewModel.Deps) {
        source = view; self.version = version; self.complete = complete; self.registered = registered; self.location = location
        _model = State(initialValue: AssistantViewsStore.shared.presentation(key: location.key, scope: location.scope,
            view: view, version: version, complete: complete, registered: registered, deps: deps))
    }
    private var link: Binding<LinkTarget?> {
        Binding(get: { nil }, set: { if let url = $0?.url { openCardURL(url) } })
    }
    private var hasRichVisuals: Bool {
        model.view.sections.flatMap(\.items).contains { item in
            switch item {
            case .cellStrip, .matrixGrid, .diagram, .formula, .controlBar, .chart, .graph, .scene, .map, .html:
                return true
            default:
                return false
            }
        }
    }
    private var allowsFullscreen: Bool {
        let mode = AssistantCardDisplayMode.parse(model.root.displayMode)
        return mode != .inline || model.root.model != nil || hasRichVisuals
    }
    private var htmlRenderingContext: AssistantHTMLRenderingContext {
        AssistantHTMLRenderingContext(
            version: model.version,
            fallback: model.root.fallback,
            answered: model.record != nil || model.attempt != nil,
            enabled: AssistantHTMLSafety.executionVerified && app.features(location.scope.group).contains("assistant_html_bridge"),
            bridgeAvailable: model.registered && app.features(location.scope.group).contains("assistant_html_bridge"),
            displayMode: model.root.displayMode,
            density: app.visualAnswersDensity,
            intelligentUIV1: app.intelligentUIV1Enabled,
            isStreaming: !model.complete,
            onRequest: { request, component, expectedVersion in
                let result = await model.html(request, component: component, expectedVersion: expectedVersion)
                ExtensionOutcome.show(result, app: app, link: link)
                if case .reply = request { return model.record != nil }
                return result.url != nil
            }
        )
    }
    /// True when the card hosts a single seamless HTML component with no outer chrome (sub-page, reply record, or retry),
    /// allowing `AssistantHTMLCard` to own a single borderless surface without nested padding.
    nonisolated static func usesBareHTMLSurface(
        view: ExtensionView,
        intelligentUIV1: Bool,
        density: VisualAnswersDensity,
        onSubPage: Bool,
        hasRecord: Bool,
        hasAttempt: Bool
    ) -> Bool {
        guard intelligentUIV1, !onSubPage, !hasRecord, !hasAttempt, density != .textOnly else { return false }
        let items = view.sections.flatMap(\.items)
        guard items.count == 1, case .html = items[0] else { return false }
        return true
    }

    private var isStandaloneSeamlessHTML: Bool {
        Self.usesBareHTMLSurface(
            view: model.view,
            intelligentUIV1: app.intelligentUIV1Enabled,
            density: app.visualAnswersDensity,
            onSubPage: model.page != nil,
            hasRecord: model.record != nil,
            hasAttempt: model.attempt != nil
        )
    }
    /// The card's surface and type follow main chat's editorial look (#23611).
    private var useEditorialV35: Bool { app.intelligentUIV1Enabled || hasRichVisuals || model.root.model != nil }
    private var standaloneHTML: Bool { AssistantRichMarkdown.supports(model.root) && isStandaloneSeamlessHTML }

    /// On its first page in the Summary tray, the tray's header and status line say the title and the status
    /// (`assistantCardPinned`).
    private var headless: Bool { inPinnedBar && model.page == nil }
    /// What the sections draw: without a leading `status` section where the count row says it.
    private var shown: ExtensionView { headless ? withoutLeadingStatus(model.view) : model.view }

    /// The card's title row, sections, fallback and answer, top to bottom.
    private var content: some View {
        let supported = AssistantRichMarkdown.supports(model.root)
        let density = app.visualAnswersDensity
        let textOnly = density == .textOnly
        let standaloneHTML = self.standaloneHTML
        let compactCollapsed = !standaloneHTML && density == .compact && hasRichVisuals && !compactExpanded
        let useEditorialV35 = self.useEditorialV35
        return VStack(alignment: .leading, spacing: useEditorialV35 ? EditorialV35.sectionGap : Theme.Space.m) {
            if !standaloneHTML, !headless, let title = model.view.title, !title.isEmpty {
                HStack(spacing: Theme.Space.s) {
                    if model.page != nil {
                        Button { model.back() } label: { ThemedIcon(Theme.Icon.back) }
                            .themedButton().accessibilityLabel("Back to the card's previous page")
                    }
                    Text(title)
                        .font(useEditorialV35 ? EditorialV35.cardTitleFont : Theme.Font.heading)
                        .foregroundStyle(useEditorialV35 ? EditorialV35.ink : Color.primary)
                        .accessibilityAddTraits(.isHeader)
                    Spacer(minLength: Theme.Space.xs)
                    if supported && !textOnly && !compactCollapsed && allowsFullscreen {
                        if useEditorialV35 {
                            Button { fullscreenPresented = true } label: {
                                ThemedIcon(Theme.Icon.expandMessage)
                                    .font(Theme.Font.captionStrong)
                                    .foregroundStyle(EditorialV35.ink3)
                                    .frame(width: EditorialV35.microButtonSize, height: EditorialV35.microButtonSize)
                                    .background(EditorialV35.inset, in: .circle)
                            }
                            .buttonStyle(.plain)
                            .accessibilityLabel(String(localized: "Expand"))
                            .accessibilityIdentifier("assistant-view-expand")
                        } else {
                            Button { fullscreenPresented = true } label: { ThemedIcon(Theme.Icon.expandMessage) }
                                .themedButton()
                                .accessibilityLabel(String(localized: "Expand"))
                                .accessibilityIdentifier("assistant-view-expand")
                        }
                    }
                }
            } else if model.page != nil {
                Button { model.back() } label: { Label("Back [Task Sheets 572cf4]", systemImage: Theme.Icon.back).lineLimit(1) }
                    .themedButton()
            }
            if supported && !textOnly && !compactCollapsed {
                ExtensionViewStack(view: shown, model: model, cards: false, titles: true, link: link)
                    .environment(\.pluginUICompact, true)
                    .environment(\.extensionV14Runtime, model.v14Runtime)
                    .environment(\.assistantHTMLRendering, htmlRenderingContext)
            } else if compactCollapsed {
                HStack(spacing: Theme.Space.s) {
                    if let fallback = model.view.fallback ?? model.root.fallback {
                        Text(fallback).font(Theme.Font.secondary).foregroundStyle(EditorialV35.ink2).lineLimit(2)
                    }
                    Spacer(minLength: Theme.Space.s)
                    Button {
                        compactExpanded = true
                        if AssistantCardDisplayMode.parse(model.root.displayMode).iosPresentationMode == .fullscreen {
                            fullscreenPresented = true
                        }
                    } label: {
                        Label(String(localized: "Expand"), systemImage: Theme.Icon.expandMessage)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(EditorialV35.inkInverse)
                            .lineLimit(1)
                            .padding(.horizontal, EditorialV35.ctaPadH)
                            .padding(.vertical, EditorialV35.pillPadV)
                            .background(EditorialV35.ink, in: .capsule)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("assistant-view-compact-expand")
                }
            }
            if !supported || textOnly || model.view.sections.flatMap(\.items).isEmpty, let fallback = model.view.fallback ?? model.root.fallback {
                Text(fallback).font(Theme.Font.body).textSelection(.enabled)
            }
            if let record = model.record {
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.success).foregroundStyle(useEditorialV35 ? EditorialV35.botanicalSage : Theme.positive)
                    Text(status(record)).font(Theme.Font.caption).foregroundStyle(useEditorialV35 ? EditorialV35.ink2 : Color.secondary)
                        .accessibilityIdentifier("assistant-view-answer")
                }
                if let error = record.error, !error.isEmpty { Text(error).font(Theme.Font.caption).foregroundStyle(useEditorialV35 ? EditorialV35.terracotta : Theme.danger) }
                if let text = record.text, !text.isEmpty { Text(text).font(Theme.Font.secondary).textSelection(.enabled) }
                ForEach((record.values ?? [:]).keys.sorted(), id: \.self) { name in
                    Text("\(name): \(record.values?[name] ?? "")").font(Theme.Font.secondary).textSelection(.enabled)
                }
            } else if let attempt = model.attempt, !attempt.sending {
                Text("The submission isn't confirmed yet; it won't change the choice or send twice.").font(Theme.Font.caption).foregroundStyle(useEditorialV35 ? EditorialV35.ochreSand : Theme.caution)
                Button { Task { ExtensionOutcome.show(await model.retry(), app: app, link: link) } } label: {
                    Label("Retry Original Choice", systemImage: Theme.Icon.retry).lineLimit(1)
                }
                .themedButton().accessibilityIdentifier("assistant-view-retry")
            }
        }
    }

    /// The card in its frame, or, in the Summary tray, on the tray's own surface.
    @ViewBuilder private var framed: some View {
        if inPinnedBar {
            content.frame(maxWidth: .infinity, alignment: .leading)
        } else {
            content.frame(maxWidth: .infinity, alignment: .leading)
                .modifier(AssistantCardSurface(editorial: useEditorialV35, bare: standaloneHTML))
        }
    }

    var body: some View {
        framed
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("assistant-view-card")
        .accessibilityValue(model.pending != nil ? String(localized: "Waiting for confirmation") : model.record != nil ? String(localized: "Selected [Interactive Assistant View Card 3f4ebc]") : String(localized: "Ready [Interactive Assistant View Card 1ee890]"))
        .alert(model.pending?.action.confirm ?? (model.changed ? String(localized: "The card changed. Submit with the new content?") : String(localized: "Confirm Card Action")), isPresented: Binding(
            get: { model.pending != nil }, set: { if !$0 { model.decline() } }), presenting: model.pending) { _ in
                Button {
                    guard let selection = model.claimConfirmation() else { return }
                    Task { ExtensionOutcome.show(await model.confirm(selection), app: app, link: link) }
                } label: { Text("OK [Interactive Assistant View Card fac2a6]").lineLimit(1) }
                    .accessibilityIdentifier("assistant-view-confirm")
                Button("Cancel", role: .cancel) { model.decline() }
            } message: { _ in
                Text(confirmationText)
            }
        .pluginLinks($openedWeb)
        .sheet(item: $openedFile) { FileViewer(ref: $0) }
        .sheet(item: $openedKnowledge) { entry in
            NavigationStack { KnowledgeDetailView(entry: entry).toolbar { SheetClose { openedKnowledge = nil } } }
        }
        .fullScreenCover(isPresented: $fullscreenPresented) {
            NavigationStack {
                ScrollView {
                    ExtensionViewStack(view: model.view, model: model, cards: false, titles: true, link: link)
                        .environment(\.pluginUICompact, false)
                        .environment(\.extensionV14Runtime, model.v14Runtime)
                        .environment(\.assistantHTMLRendering, htmlRenderingContext)
                        .padding(Theme.Space.page)
                }
                .navigationTitle(model.view.title ?? "")
                .navigationBarTitleDisplayMode(.inline)
                .toolbar {
                    SheetClose(id: "assistant-view-fullscreen-close") { fullscreenPresented = false }
                }
            }
            .accessibilityIdentifier("assistant-view-fullscreen")
        }
        .onAppear { model.update(source, version: version, complete: complete); model.registered = registered }
        .onDisappear { model.decline() }
        .onChange(of: source) { _, next in model.update(next, version: version, complete: complete) }
        .onChange(of: version) { _, next in model.update(source, version: next, complete: complete) }
        .onChange(of: complete) { _, next in model.update(source, version: version, complete: next) }
        .onChange(of: registered) { _, next in model.registered = next }
        .onChange(of: model.record) { _, record in if record != nil { model.decline() } }
    }
    private func openCardURL(_ url: URL) {
        guard AssistantViewLink.allowed(url) else { return }
        if url.scheme?.lowercased() == "https" {
            if let openLink { openLink(url) } else { openedWeb = LinkTarget(url: url) }
            return
        }
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: false) else { return }
        let parts = components.percentEncodedPath.split(separator: "/").compactMap { String($0).removingPercentEncoding }
        switch components.host?.lowercased() {
        case "session" where parts.count == 2:
            app.openInPage(SessionKey(group: location.scope.group, machineID: parts[0], sessionID: parts[1]),
                           push: conversationAgentPush(pushChat))
        case "task" where parts.count == 1:
            app.selectHub(location.scope.group)
            TaskNavigationRouter.shared.openTask(parts[0])
        case "file" where parts.count == 2:
            openedFile = FileRef(group: location.scope.group, machineID: parts[0], path: parts[1])
        case "kb" where parts.count >= 2:
            guard KBKind(rawValue: parts[0]) != nil else {
                app.toast = Toast(String(localized: "Can't open this Knowledge path"), style: .error)
                return
            }
            app.selectHub(location.scope.group)
            let id = parts.dropFirst().joined(separator: "/")
            openedKnowledge = KBEntry(kind: parts[0], id: id, name: id, relevance: 0)
        case "terminal" where parts.count == 1:
            _ = app.openHubPage(.machineTerminal(id: parts[0]), group: location.scope.group)
        case "ext-terminal" where parts.count == 2:
            if let base = app.hubAddresses(location.scope.group).first,
               let ext = parts[0].addingPercentEncoding(withAllowedCharacters: .urlPathAllowed),
               let target = parts[1].addingPercentEncoding(withAllowedCharacters: .urlPathAllowed),
               let webURL = URL(string: "\(base.absoluteString.trimmingCharacters(in: CharacterSet(charactersIn: "/")))/extension/\(ext)/terminal/\(target)") {
                openedWeb = LinkTarget(url: webURL)
            } else {
                app.toast = Toast(String(localized: "Can't open this card target"), style: .error)
            }
        default: app.toast = Toast(String(localized: "Can't open this card target"), style: .error)
        }
    }
    private var confirmationText: String {
        guard let selection = model.pending else { return "" }
        var text = selection.action.reply ?? selection.action.open ?? ""
        for (name, value) in selection.values.sorted(by: { $0.key < $1.key }) { text += String(localized: "\\n\(name): \(value)") }
        return text
    }
    private func status(_ record: ExtensionViewAction) -> String {
        switch record.status {
        case "pending": String(localized: "Selected · Waiting to send")
        case "sent": String(localized: "Selected · Sent")
        case "failed": String(localized: "Selected · Send failed")
        default: String(localized: "Selected · Syncing status")
        }
    }
}

private struct AssistantCardSurface: ViewModifier {
    var editorial: Bool
    var bare = false

    func body(content: Content) -> some View {
        if bare {
            content
        } else if editorial {
            content.editorialCard()
        } else {
            content.card(padding: Theme.Space.m)
        }
    }
}
