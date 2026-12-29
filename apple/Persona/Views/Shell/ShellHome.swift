import BeautifulUI
import SwiftUI

/// Pure testable presentation configuration shared by `ShellHome` (iPhone / unfolded Duo) and `AssistantHome`
/// (iPad / Mac / Vision Pro) so both new-conversation surfaces share one scroll, safe-area inset, fade, error,
/// and readiness composition without behavioral drift.
nonisolated struct NewConversationHomeLayout: Equatable, Sendable {
    enum Mode: Equatable, Sendable {
        case shell
        case assistant
    }

    /// How far the welcome fades out above the bottom stack instead of ending in a hard edge.
    static let fade = Theme.Space.xl

    var mode: Mode

    var isShell: Bool { mode == .shell }
    var welcomeCardRows: Int? { isShell ? 2 : nil }
    var welcomeHorizontalPadding: CGFloat { isShell ? Theme.Space.l : Theme.Space.xl }
    var welcomeBottomPadding: CGFloat { isShell ? 0 : Theme.Space.xl }
    var showsTabBarNotice: Bool { isShell }
    var showsNeedsYou: Bool { isShell }
    var showsErrorBeforePending: Bool { isShell }
    var tracksMentionAndNeedsRoom: Bool { isShell }

    static let shell = NewConversationHomeLayout(mode: .shell)
    static let assistant = NewConversationHomeLayout(mode: .assistant)
}

/// Shared new-conversation home container backing both `ShellHome` and `AssistantHome`.
struct NewConversationHome<FallbackComposer: View>: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var typeSize
    /// iPhone Duo's bars down the side: the top bar is the side rail, and the page's top is free.
    @Environment(\.shellRailEdge) private var railEdge
    /// The bar beside the status bar (the open iPhone Duo upright, #7682): the page starts that much higher.
    @Environment(\.statusBarRow) private var statusRow
    @Environment(\.shell) private var shell
    #if os(iOS)
    @Environment(\.duoExpandedSafeBottom) private var duoExpandedSafeBottom
    #endif
    let layout: NewConversationHomeLayout
    var pending: PendingStart?
    var error: String?
    /// Clear context (#5100): the same composer, an empty middle. Not the centered new-chat page.
    var cleared = false
    @Binding var launcher: String?
    /// The model picked under `launcher` (#11472).
    @Binding var launcherModel: String?
    @Binding var mode: String
    @Binding var effort: String
    var openInbox: ((InboxItem) -> Void)? = nil
    var onTokenUsage: (() -> Void)? = nil
    var resend: () -> Void = {}
    var delete: () -> Void = {}
    /// The composer's phone icon opens the conversation for a call (docs/assistant/voice.md 6.14).
    var call: StarterCall? = nil
    var send: (String, [ImagePayload]) -> Void
    var welcomeSend: ((String, [ImagePayload]) -> Void)? = nil
    var showsOpeningLine: Bool? = nil
    var useFallbackComposer = false
    @ViewBuilder var fallbackComposer: (_ blocked: Bool, _ gate: SendGate?) -> FallbackComposer
    @State private var room = NeedsRoom()
    @State private var route: ReadinessRoute?
    /// The composer's @ list is open (#2319): Needs You steps aside for it.
    @State private var mentionOpen = false
    /// The page the @ list opens over: no more than 40% of it, nor more than it leaves besides the top bar and the
    /// footer (`MentionMenu.cap`).
    @State private var listRoom = PageMentionRoom()

    /// A start under way on Persona's page (a call's too, `AssistantStarts`): nothing else starts until it settles.
    private var starting: Bool { model.assistantStarts.busy(model.api?.group ?? "") }

    /// Nothing can be sent: a first message is spinning up, a call's start is under way (`starting`), or the manager
    /// the page shows is offline.
    private var blocked: Bool { pending != nil || starting || model.assistantManagerOffline != nil }

    /// What the page leaves free at its top for the bar.
    private var topRoom: CGFloat {
        layout.isShell ? AssistantTopBar.room(railEdge) - statusRow.lift : AssistantTopBar.height
    }

    private var footerSurface: Color {
        layout.isShell ? Theme.pageBackground : Theme.groupedPage
    }

    /// What the page shows: the start error, or under `-showHomeState error` a sample one on shell (screenshots).
    private var shownError: String? {
        #if DEBUG
        if layout.isShell, UserDefaults.standard.string(forKey: "showHomeState") == "error" {
            return "没能开始对话：hub 没有回应（请求超时）" // i18n-ignore
        }
        #endif
        return error
    }

    private var duoLandscapeBottomClearance: CGFloat? {
        #if os(iOS)
        guard layout.isShell, let safeBottom = duoExpandedSafeBottom, !KeyboardState.shared.isUp else { return nil }
        return DuoExpandedBottomLayout.restingBottomClearance(windowSafeBottom: safeBottom)
        #else
        return nil
        #endif
    }

    private var footerBottomPadding: CGFloat {
        if layout.isShell {
            return DuoExpandedBottomLayout.chatFooterBottomPadding(
                duoLandscapeClearance: duoLandscapeBottomClearance,
                composerTyping: false
            )
        }
        return Theme.Space.s
    }

    var body: some View {
        homeScroll()
            .safeAreaInset(edge: .bottom, spacing: 0) {
                homeFooter()
            }
            #if os(iOS)
            .ignoresSafeArea(.container, edges: duoLandscapeBottomClearance != nil ? .bottom : [])
            #endif
            .keepsHeightUnderUndockedKeyboard() // the composer stays at the bottom under a floating keyboard (#2565)
            .onGeometryChange(for: CGSize.self) { $0.size } action: { size in
                guard layout.tracksMentionAndNeedsRoom else { return }
                room.pageAtRest(size)
                if abs(listRoom.mentionPage - size.height) >= 1 { listRoom.mentionPage = size.height }
            }
            .onChange(of: topRoom, initial: true) { _, top in
                if layout.tracksMentionAndNeedsRoom { listRoom.mentionReserved = top }
            }
            .navigationTitle(layout.isShell ? model.assistantShownName : "Persona")
            .task(id: launcher) { if pending == nil { await model.warmAssistant(launcher: launcher) } }
            .modifier(ReadinessRefresh())
            .readinessSheets($route)
            .stackSegment()
    }

    @inline(never) private func homeScroll() -> AnyView {
        let chatLayout = ChatLayout(on: true, reading: shell?.phoneChats == true)
        let bottomMargin: CGFloat = pending == nil
            ? NewConversationHomeLayout.fade
            : (layout.isShell ? ChatView.newestGap(for: chatLayout) : ChatView.newestGap)
        let scroll = ScrollView {
            if let pending {
                FirstMessagePending(
                    pending: pending,
                    name: model.assistantShownName,
                    shell: layout.isShell,
                    resendable: !starting,
                    resend: resend,
                    delete: delete
                )
                // The page's height inside its margins, the message at its bottom (a long one runs up out of it, as the
                // chat shows its newest end).
                .containerRelativeFrame(.vertical, alignment: .bottom)
            } else if cleared {
                Color.clear
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .accessibilityIdentifier("main-cleared")
            } else {
                VStack(alignment: .leading, spacing: Theme.Space.xl) {
                    // Its errors stay over the composer, where the send was.
                    AssistantWelcome(
                        send: welcomeSend ?? send,
                        openHelp: { route = .help($0, machine: nil) },
                        onTokenUsage: onTokenUsage,
                        cardRows: layout.welcomeCardRows
                    )
                    .disabled(starting) // its suggestions start a conversation too
                }
                .padding(.horizontal, layout.welcomeHorizontalPadding)
                .padding(.bottom, layout.welcomeBottomPadding)
                .frame(maxWidth: ChatView.readableWidth)
                .frame(maxWidth: .infinity)
            }
        }
        .scrollDismissesKeyboard(.interactively)
        .dismissesKeyboardOnTap()
        .contentMargins(.top, topRoom, for: .scrollContent)
        // Room to scroll the last things to ask clear of the fade.
        .contentMargins(.bottom, bottomMargin, for: .scrollContent)
        if layout.isShell {
            return scroll
                .onPreferenceChange(WelcomeFold.self) { room.fold = $0 }
                .background(Theme.pageBackground.ignoresSafeArea())
                .stackSegment()
        } else {
            return scroll
                .themedGroupedPage()
                .stackSegment()
        }
    }

    @inline(never) private func homeFooter() -> AnyView {
        let showError = layout.showsErrorBeforePending
            ? (pending == nil || pending?.failed != nil)
            : (pending?.failed != nil)
        let gate = model.readinessGate(route: $route)
        return VStack(alignment: .leading, spacing: Theme.Space.m) {
            // On the welcome (shell) and under a failed first message (#1368): why it failed, what to do about it.
            if showError, let error = shownError {
                StartErrorNote(text: error)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: {
                        if layout.tracksMentionAndNeedsRoom { room.error = $0 }
                    }
            }
            if pending == nil || pending?.failed != nil {
                VStack(spacing: Theme.Space.m) {
                    if layout.showsTabBarNotice {
                        TabBarNotice() // where the navigation went, the first time the places are along the foot (#24480)
                    }
                    PushHealthNotice(group: model.hub?.group ?? "")
                    ReadinessHomeCard(route: $route)
                }
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: {
                    if layout.tracksMentionAndNeedsRoom { room.card = $0 }
                }
                .onDisappear { if layout.tracksMentionAndNeedsRoom { room.card = 0 } }
            }
            if layout.showsNeedsYou, let openInbox, pending == nil, !mentionOpen, !cleared {
                ShellNeedsYou(maxHeight: room.needs(withError: shownError != nil, top: topRoom), openInbox: openInbox).shellScaled()
            }
            // A call's start holds the page (the call was hung up, or minimised): say why it waits (#31254).
            if showsOpeningLine ?? StarterOpeningLine.shows(starting: starting, pending: pending != nil, call: call, voice: model.voice) {
                StarterOpeningLine()
            }
            if let m = model.assistantManagerOffline { ManagerOfflineNote(manager: m) }
            if useFallbackComposer {
                fallbackComposer(blocked, gate)
            } else {
                StarterComposer(
                    disabled: blocked,
                    shell: StarterComposer.ShellModes(launcher: $launcher, launcherModel: $launcherModel, mode: $mode, effort: $effort),
                    gate: gate,
                    offersClear: cleared && pending == nil,
                    call: call,
                    send: send
                )
                .environment(\.phoneChatComposer, layout.isShell && shell?.phoneChats == true)
                .environment(\.mentionRoom, listRoom)
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: {
                    if layout.tracksMentionAndNeedsRoom { room.composerAtRest($0, typeSize: typeSize) }
                }
                .onPreferenceChange(MentionMenuOpen.self) { open in
                    guard layout.tracksMentionAndNeedsRoom else { return }
                    withAnimation(Theme.Motion.standard) { mentionOpen = open }
                }
            }
        }
        .padding(.horizontal, layout.isShell && shell?.phoneChats == true ? Theme.PhoneChats.inset : Theme.Space.m)
        .padding(.bottom, footerBottomPadding)
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { h in
            if layout.tracksMentionAndNeedsRoom, abs(listRoom.mentionFooter - h) >= 1 { listRoom.mentionFooter = h }
        }
        .frame(maxWidth: ChatView.readableWidth)
        .frame(maxWidth: .infinity)
        // The welcome reaches down here: back what needs the user and the field with the page, or the cards read
        // through them; above them the welcome fades out (a hard edge cut the cards in two).
        .background(alignment: .top) {
            LinearGradient(colors: [footerSurface.opacity(0), footerSurface], startPoint: .top, endPoint: .bottom)
                .frame(height: NewConversationHomeLayout.fade)
                .offset(y: -NewConversationHomeLayout.fade)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
        }
        .background(footerSurface.ignoresSafeArea(edges: .bottom))
        .stackSegment()
    }
}

/// A new conversation in the shell uses the shared `AssistantWelcome`:
/// greeting, what Persona can reach, things to ask), and over the composer what needs the user right now — agents
/// waiting on them and the inbox's Needs You — one quiet line each, as many as fit under the welcome's first two rows of things
/// to ask (`NeedsRoom`). While the conversation spins up, the first message and a typing line so the send feels instant.
struct ShellHome: View {
    var pending: PendingStart?
    var error: String?
    /// Clear context (#5100): the same composer, an empty middle. Not the centered new-chat page.
    var cleared = false
    @Binding var launcher: String?
    /// The model picked under `launcher` (#11472).
    @Binding var launcherModel: String?
    @Binding var mode: String
    @Binding var effort: String
    var openInbox: (InboxItem) -> Void
    var onTokenUsage: (() -> Void)? = nil
    var resend: () -> Void = {}
    var delete: () -> Void = {}
    /// The composer's phone icon opens the conversation for a call (docs/assistant/voice.md 6.14).
    var call: StarterCall? = nil
    var send: (String, [ImagePayload]) -> Void

    var body: some View {
        NewConversationHome(
            layout: .shell,
            pending: pending,
            error: error,
            cleared: cleared,
            launcher: $launcher,
            launcherModel: $launcherModel,
            mode: $mode,
            effort: $effort,
            openInbox: openInbox,
            onTokenUsage: onTokenUsage,
            resend: resend,
            delete: delete,
            call: call,
            send: send
        ) { _, _ in
            EmptyView()
        }
    }
}

/// How tall Needs You may be on the new conversation page: what is left between the end of the welcome's first two rows of
/// things to ask and the composer (2026-11-02, #283: on iPhone Duo's outer screen three rows and the composer took half of the
/// screen and cut the suggestions in two). It shows as many rows as fit there; with no room for a row and its "N more"
/// line, one line: the first row with the rest as a "+N" at its end (#28095: under the tab bar the room went below a row
/// and its line at the default text size). No limit until it is all measured.
private struct NeedsRoom {
    /// The page's height with the keyboard down: the most it has been at this width. The keyboard makes the whole page
    /// shorter (not its safe area: `ignoresSafeArea(.keyboard)` does not get the height back), and typing must not take
    /// rows away; turning the phone or the other screen of an iPhone Duo changes the width.
    private(set) var page: CGFloat = 0
    private var pageWidth: CGFloat = 0
    /// Where the welcome's things to ask that stay in view end, from the top of the scroll content (`WelcomeFold`).
    var fold: CGFloat = 0
    /// The composer at rest, one line: the least it has been at this text size (typing grows it, which must not take
    /// rows away either).
    private(set) var composer: CGFloat = 0
    private var composerSize: DynamicTypeSize?
    /// The start error over Needs You, while it shows.
    var error: CGFloat = 0
    /// The readiness card over Needs You (`ReadinessHomeCard`), while it shows.
    var card: CGFloat = 0

    mutating func pageAtRest(_ size: CGSize) {
        guard size.height > 0 else { return }
        page = size.width == pageWidth ? max(page, size.height) : size.height
        pageWidth = size.width
    }

    mutating func composerAtRest(_ height: CGFloat, typeSize: DynamicTypeSize) {
        guard height > 0 else { return }
        composer = composerSize == typeSize && composer > 0 ? min(composer, height) : height
        composerSize = typeSize
    }

    /// `top`: what the page leaves free at its top for the bar (`AssistantTopBar.room`).
    func needs(withError: Bool, top: CGFloat = AssistantTopBar.height) -> CGFloat {
        guard page > 0, fold > 0, composer > 0 else { return .infinity }
        // Under it: the composer, the stack's spacing and bottom padding (ShellHome), the error and its spacing.
        let below = composer + Theme.Space.m + Theme.Space.s + (withError ? error + Theme.Space.m : 0) + (card > 0 ? card + Theme.Space.m : 0)
        return page - top - fold - NewConversationHomeLayout.fade - below
    }
}

/// Offers its one subview exactly `height` (its own ideal height when that is unlimited) whatever the parent offers, and
/// takes the subview's own size, so a `ViewThatFits` in it picks what fits in `height`. A `.frame(maxHeight:)` would itself
/// grow to `height`; going by the parent's offer, the stack in `safeAreaInset` offers less while the keyboard is up and
/// rows dropped as soon as the composer was focused.
private struct AtMostHeight: Layout {
    var height: CGFloat

    private func offer(width: CGFloat?) -> ProposedViewSize {
        ProposedViewSize(width: width, height: height.isFinite ? max(0, height) : nil)
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        subviews.first?.sizeThatFits(offer(width: proposal.width)) ?? .zero
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: offer(width: bounds.width))
    }
}

/// Over the new conversation's composer while a call's start holds Persona's page and nothing else says so (#31254): the
/// call was hung up, minimised, or its "Calling…" row went, and the hub is still opening the conversation. The composer,
/// the suggestions, Resend and the phone icon wait until it settles; the line is the chat's own typing line, so it
/// reads as the page working, not as an error.
struct StarterOpeningLine: View {
    /// Whether the page shows it: a start holds the page and no first message stands in for it, and no "Calling…" row
    /// (the iPad's voice chat dialing from the page) already says the conversation is opening.
    static func shows(starting: Bool, pending: Bool, call: StarterCall?, voice: (any ConversationVoice)?) -> Bool {
        guard starting, !pending else { return false }
        guard let call, let voice else { return true }
        return voice.starterDialing(page: call.page) == nil
    }

    var body: some View {
        TypingIndicator(text: String(localized: "Opening the conversation…"))
            .padding(.horizontal, Theme.Space.s)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("starter-opening")
    }
}

/// Why a new conversation's first message did not start (#1368), over the composer: Persona's new conversation and a
/// space's page (`FailedFirstMessage`, #19500) say it the same way, whole in every style. Over a space's composer with
/// the keyboard up the page is short, and the Liquid Glass line was cut to one line with an ellipsis.
struct StartErrorNote: View {
    var text: String

    var body: some View {
        ThemedErrorNote(text: text)
    }
}

/// What needs the user, over the empty composer: the agents waiting on them (an answer, an approval, a plan), then the
/// inbox's Needs You, newest first — three at most, fewer when `maxHeight` has no room for them (one at least), then where
/// the rest are. A tap opens it where it lives.
struct ShellNeedsYou: View {
    @Environment(AppModel.self) private var model
    @Environment(\.pushInboxChat) private var pushChat
    /// How tall it may be (`NeedsRoom`).
    var maxHeight: CGFloat = .infinity
    var openInbox: (InboxItem) -> Void

    private enum Line: Identifiable {
        case agent(Interaction)
        case inbox(InboxItem)

        var id: String {
            switch self {
            case .agent(let ix): "ix-" + ix.id
            case .inbox(let it): "in-" + it.key
            }
        }
    }

    private var lines: [Line] {
        #if DEBUG
        // `-showHomeState empty`: nothing needs the user (screenshots).
        if UserDefaults.standard.string(forKey: "showHomeState") == "empty" { return [] }
        #endif
        // The current assistant's, as its Agents and Inbox pages list them.
        let agents = model.scopedInteractions.filter { !model.isMuted($0.sessionKey) }.map(Line.agent)
        #if os(iOS)
        if model.hiddenNavigationPages.contains(.inbox) { return agents }
        #endif
        let inbox = InboxStore.shared.scopedItems
            .filter { !$0.isDone && $0.triage == .action }
            .sorted { ($0.updatedAt ?? .distantPast) > ($1.updatedAt ?? .distantPast) }
            .map(Line.inbox)
        return agents + inbox
    }

    var body: some View {
        let all = lines
        if !all.isEmpty {
            AtMostHeight(height: maxHeight) {
                ViewThatFits(in: .vertical) {
                    list(all, shown: 3)
                    list(all, shown: 2)
                    list(all, shown: 1)
                    // No room for a row and the line under it over the things to ask (the tab bar under the
                    // composer, large text, a notice): one line, where a row and "N more" took two (#28095). The
                    // first row with the rest folded into a "+N" at its end, so what waits stays one tap away; the
                    // last is drawn whole when nothing fits.
                    list(all, shown: 1, folded: true)
                }
            }
        }
    }

    /// Its own height whatever it is offered: `body` picks the first that fits. `folded` is one line: the first row
    /// with the rest as a "+N" at its end; BeautifulUI's card, which has no such row, shows its count line alone.
    private func list(_ all: [Line], shown: Int, folded: Bool = false) -> some View {
        StyleAdaptiveView {
            beautiful(all, shown: folded ? (all.count == 1 ? 1 : 0) : shown)
        } plain: {
            plain(all, shown: shown, folded: folded)
        }
        .fixedSize(horizontal: false, vertical: true)
    }

    /// The line for what is not shown: how many are left and where they are. The inbox holds only its own: once agents
    /// are among them it says Needs You, and with only agents left it opens Agents.
    /// With none shown above it, it is the count alone ("3 need you").
    private func more(_ hidden: ArraySlice<Line>, noneShown: Bool = false) -> (text: String, open: () -> Void) {
        let agents = hidden.filter { if case .agent = $0 { true } else { false } }.count
        let text = noneShown ? StateName.count(.needsYou, hidden.count)
            : agents > 0 ? String(localized: "\(hidden.count) more need you") : String(localized: "\(hidden.count) more in Inbox")
        return (text, { [model] in model.selectedTab = agents == hidden.count ? .chats : .mail })
    }

    /// BeautifulUI's list card: a heading with how many wait, then one row per thing (its mark, who, what, a chevron).
    private func beautiful(_ all: [Line], shown: Int) -> some View {
        BUIListSection(StateName.needsYou.text, count: all.count) {
            ForEach(all.prefix(shown)) { line in beautifulRow(line) }
            if all.count > shown {
                let rest = more(all.dropFirst(shown), noneShown: shown == 0)
                Button(action: rest.open) {
                    BUIListRow(rest.text, accessory: .disclosure) {
                        IconTile(Theme.Icon.inbox, tint: Color.secondary)
                    }
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("shell-needs-more")
            }
        }
        .transition(.opacity)
        .accessibilityElement(children: .contain) // its own id; the rows keep theirs
        .accessibilityIdentifier("shell-needs-you")
    }

    @ViewBuilder private func beautifulRow(_ line: Line) -> some View {
        switch line {
        case .agent(let ix):
            Button { InboxWaitingOpen.session(ix.sessionKey, currentHub: model.hub?.group, push: pushChat, open: { model.open(ix.sessionKey) }) } label: {
                BUIListRow(agentName(ix), detail: oneLine(ix.summary ?? ix.questions?.first?.question ?? ix.title),
                           accessory: .disclosure, detailLines: 1) {
                    IconTile(ix.symbol, tint: Theme.needsYou)
                }
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("shell-needs-agent")
        case .inbox(let it):
            Button { openInbox(it) } label: {
                BUIListRow(it.title, detail: oneLine(it.summary ?? it.preview), accessory: .disclosure, detailLines: 1) {
                    beautifulMark(it)
                }
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("shell-needs-inbox")
        }
    }

    /// An inbox item's mark: Feishu's logo on a white tile, or its kind's symbol on the accent.
    @ViewBuilder private func beautifulMark(_ it: InboxItem) -> some View {
        if let brand = Self.brand(it) {
            BrandTile(brand)
        } else {
            IconTile(Self.symbol(it), tint: Theme.accent)
        }
    }

    private func oneLine(_ s: String) -> String { s.replacingOccurrences(of: "\n", with: " ") }

    private func plain(_ all: [Line], shown: Int, folded: Bool = false) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            if folded, shown == 1, let first = all.first, all.count > 1 {
                let rest = more(all.dropFirst())
                HStack(spacing: Theme.Space.flush) {
                    row(first)
                    Button(action: rest.open) {
                        Text(verbatim: "+" + (all.count - 1).formatted())
                            .font(Theme.Font.body)
                            .monospacedDigit()
                            .foregroundStyle(.secondary)
                            .padding(.leading, Theme.Space.s)
                            .padding(.trailing, Theme.Space.l)
                            .scaledFrame(minHeight: Theme.Size.box56)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(rest.text)
                    .accessibilityIdentifier("shell-needs-more")
                }
            } else {
                ForEach(all.prefix(shown)) { line in row(line) }
            }
            if !folded, all.count > shown {
                let rest = more(all.dropFirst(shown), noneShown: shown == 0)
                Button(action: rest.open) {
                    HStack(spacing: Theme.Space.m) {
                        ThemedIcon(Theme.Icon.inbox)
                            .font(Theme.Font.heading)
                            .foregroundStyle(.secondary)
                            .scaledFrame(width: Theme.Size.icon)
                        Text(rest.text).font(Theme.Font.body).foregroundStyle(.secondary).lineLimit(1)
                        Spacer(minLength: 0)
                    }
                    .modifier(LineFrame())
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("shell-needs-more")
            }
        }
        .transition(.opacity)
        .accessibilityElement(children: .contain) // its own id; the rows keep theirs
        .accessibilityIdentifier("shell-needs-you")
    }

    @ViewBuilder private func row(_ line: Line) -> some View {
        switch line {
        case .agent(let ix):
            Button { InboxWaitingOpen.session(ix.sessionKey, currentHub: model.hub?.group, push: pushChat, open: { model.open(ix.sessionKey) }) } label: {
                HStack(spacing: Theme.Space.m) {
                    ThemedIcon(ix.symbol)
                        .font(Theme.Font.heading)
                        .foregroundStyle(Theme.needsYou)
                        .scaledFrame(width: Theme.Size.icon)
                    text(who: agentName(ix), what: ix.summary ?? ix.questions?.first?.question ?? ix.title)
                }
                .modifier(LineFrame())
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("shell-needs-agent")
        case .inbox(let it):
            Button { openInbox(it) } label: {
                HStack(spacing: Theme.Space.m) {
                    mark(it)
                    text(who: it.title, what: it.summary ?? it.preview)
                }
                .modifier(LineFrame())
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("shell-needs-inbox")
        }
    }

    /// ChatGPT's rows: one line of large gray text.
    private func text(who: String, what: String) -> some View {
        // All in the secondary gray like ChatGPT's rows; the name a step darker to find it at a glance.
        (Text(who).foregroundStyle(Color.primary.opacity(0.75)) + Text("  " + what.replacingOccurrences(of: "\n", with: " ")).foregroundStyle(.secondary))
            .font(Theme.Font.body)
            .lineLimit(1)
            .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder private func mark(_ it: InboxItem) -> some View {
        if let brand = Self.brand(it) {
            BrandMark(brand, side: Theme.Size.iconS)
                .scaledFrame(width: Theme.Size.icon)
        } else {
            ThemedIcon(Self.symbol(it))
                .font(Theme.Font.heading)
                .foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.icon)
        }
    }

    /// A source's own mark: Lark's for its chats, a connector's (GitHub…); nil draws the kind's symbol.
    private static func brand(_ it: InboxItem) -> String? {
        if it.connector != nil { return ConnectorText.brand(it.source) }
        return it.source == "lark" && it.kind != "doc" && it.kind != "moment" ? Theme.Brand.lark : nil
    }

    private static func symbol(_ it: InboxItem) -> String {
        if it.connector != nil { return Theme.Icon.connectors }
        return switch it.kind {
        case "doc": Theme.Icon.document
        case "moment": Theme.Icon.moments
        default: Theme.Icon.mail
        }
    }

    private func agentName(_ ix: Interaction) -> String {
        if let t = ix.sessionTitle, !t.isEmpty { return t }
        return ix.cwd.map { URL(fileURLWithPath: $0).lastPathComponent } ?? "Agent"
    }

    private struct LineFrame: ViewModifier {
        func body(content: Content) -> some View {
            content
                .padding(.horizontal, Theme.Space.l)
                .scaledFrame(minHeight: Theme.Size.box56)
                .contentShape(.rect)
        }
    }
}

/// The pages the shell pushes onto the Assistant page by value (docs/apple/ios.md「New shell」), and what those push in turn: the
/// inbox (its items and Feishu pages), the machines (a machine, its agents). One stack, values only: a value pushed on
/// top of a view-based push lands under it (docs/lessons/ios.md).
struct ShellDestinations: ViewModifier {
    @Binding var path: NavigationPath
    var enabled: Bool
    /// Injected here as well as on Assistant's stack so destination pages in a wide split receive it.
    var inboxChat: ((InboxChatRoute) -> Void)? = nil
    /// The pages the Agents list registers too (a chat, a to-do, a machine, its terminals): off in the Sidebar layout
    /// (#6332), whose one path has the Agents' (`AgentsDestinations`), the split's first pages without a back.
    var agentRoutes = true
    @StateObject private var accounts = InboxAccountState()
    @State private var pusher = SplitPush()
    @Environment(\.foldNavigation) private var foldNav
    @Environment(\.builtTree) private var builtTree
    @Environment(\.shownTree) private var shownTree

    /// The explicit closure from Assistant, or this destination's own path in the unified Sidebar layout.
    private var routeChat: ((InboxChatRoute) -> Void)? {
        if let inboxChat { return inboxChat }
        guard enabled else { return nil }
        return { route in
            path.append(route)
            foldNav?.recordAssistantAgent(key: route.key, manager: route.manager, depth: path.count,
                                          tree: builtTree, shown: shownTree)
        }
    }

    private var splitPush: SplitPush {
        pusher.set { [path = $path] value in path.wrappedValue.append(value) }
    }

    func body(content: Content) -> some View {
        if enabled {
            content
                // A place's root has ☰ in place of Back; only its sub-pages have Back. The drawer stays
                // available without putting two leading buttons on the same page (docs/design/sidebar-navigation.md).
                .navigationDestination(for: ShellRoute.self) { route in
                    // Last: in the shell this must override a split page's `navigationBarBackButtonHidden(false)`.
                    routed(place(route).modifier(FirstPage(on: !agentRoutes)).modifier(ShellPlaceRoot()))
                }
                .navigationDestination(for: AssistantProfileRoute.self) { routed($0.destination) }
                .modifier(InboxDestinations(accounts: accounts.accounts, inboxChat: routeChat, openFeishu: { path.append($0) }))
                .modifier(AgentRouteDestinations(
                    path: $path,
                    enabled: agentRoutes,
                    style: .shell(chat: routeChat, openFeishu: { path.append($0) })
                ))
                .navigationDestination(for: InboxChatRoute.self) { r in routed(ChatView(key: r.key, itemManager: r.manager).id(r.key)) }
                .environment(\.feishuOpen) { path.append($0) }
                .environment(\.pushInboxChat, routeChat)
                .environment(\.shellInboxAccounts, accounts)
                .environment(\.splitPush, splitPush)
                #if DEBUG
                .onAppear { ShellTrace.shared.note("inbox chat closure available=\(routeChat != nil)") }
                #endif
        } else {
            content
        }
    }

    /// Injects on each returned destination, not only the stack's root content (the iPad split drops the latter).
    private func routed<Content: View>(_ content: Content) -> some View {
        content
            .modifier(InboxDestinationEnvironment(chat: routeChat, openFeishu: { path.append($0) }))
            .environment(\.splitPush, splitPush)
    }

    /// The Sidebar layout's places are the split's first pages: no back to the conversation under them (#6332).
    private struct FirstPage: ViewModifier {
        var on: Bool

        func body(content: Content) -> some View {
            if on { content.splitDetailPage() } else { content }
        }
    }

    private func place(_ route: ShellRoute) -> some View { Self.place(route, path: $path, accounts: accounts) }

    /// A place's page: pushed here, or drawn as the Sidebar layout's root (#8359, `AssistantView.sidebarRootPage`).
    @ViewBuilder static func place(_ route: ShellRoute, path: Binding<NavigationPath>, accounts: InboxAccountState) -> some View {
        switch route {
        case .overview: OverviewView(onNavigate: { OverviewNavigation.perform($0, path: path) })
        case .inbox: InboxPage(path: path, accountState: accounts, embedded: true)
        case .todos:
            #if os(iOS)
            TodosPlacePage(openDetail: { (route: TodoDetailRoute) in path.wrappedValue.append(route) }) // V1 (#10465), else TodosView
            #else
            TodosView(openDetail: { (route: TodoDetailRoute) in path.wrappedValue.append(route) })
            #endif
        case .machines: MachinesView()
        case .health: HealthPlacePage()
        case .terminal: HomeTerminalView()
        case .extensionPage(let r): ExtensionNavPage(route: r)
        case .profile: AssistantProfileView()
        case .routines: AssistantRoutinesView()
        case .knowledge: KnowledgeView()
        #if os(iOS)
        case .starred: StarredMessagesPage()
        #endif
        case .recordings:
            #if os(iOS) || os(visionOS)
            RecordingsPage()
            #else
            KnowledgeView() // the Mac records nothing: its Knowledge lists the hub's recordings
            #endif
        case .publishedPages: PublishedPagesView()
        }
    }
}

/// ☰ is the one leading control at the root of a place the shell's sidebar opened; a sub-page has only Back.
/// Returning to the conversation goes through a conversation row in the drawer. Only in the iPhone shell;
/// the iPad's sidebar is a column of its own.
struct ShellPlaceRoot: ViewModifier {
    @Environment(\.shell) private var shell

    func body(content: Content) -> some View {
        #if os(iOS)
        if let shell {
            content
                .navigationBarBackButtonHidden(true)
                .toolbar {
                    ToolbarItem(placement: .topBarLeading) {
                        Button {
                            Haptics.tap()
                            shell.drawer.open()
                        } label: {
                            Label(String(localized: "Chat History [Shell Components 60636b]"), systemImage: Theme.Icon.sidebarMenu)
                                .labelStyle(.iconOnly)
                        }
                        .tint(Color.primary)
                        .accessibilityIdentifier("shell-place-sidebar")
                    }
                }
        } else {
            content
        }
        #else
        content
        #endif
    }
}

extension EnvironmentValues {
    /// The Persona conversation is in the shell (docs/apple/ios.md「New shell」): neutral bubbles, the shell's composer, modes in it.
    @Entry var shellChat = false
}
