import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Surface chrome, folding headers, compact floating chrome, and header layout modifiers for `ChatView`.
extension ChatView {
    /// Maximum readable line width for transcript rows and composer controls, applied inside the full-width ScrollView
    /// so touch-scrolling always works across 100% of the detail pane including outer margins.
    var readingMeasure: CGFloat {
        #if os(iOS)
        if style == .dev && horizontalSizeClass == .regular && pane != .chat {
            return .infinity
        }
        if wideWidth { return Self.wideReadableWidth }
        return UIDevice.current.userInterfaceIdiom == .phone ? Self.duoReadableWidth : Self.readableWidth
        #else
        return Self.readableWidth
        #endif
    }

    @inline(never) func applyChatSurface(_ base: AnyView) -> AnyView {
        // The header's overlay and the side-bars top under it start a segment of their own (#9709): the chain had grown
        // two longer at its end, where each slot holds all before it.
        // Keep the surface full-width so the transcript ScrollView accepts scroll drags anywhere across the pane;
        // `readingMeasure` constrains inner transcript rows and footer controls instead.
        let beforeHeader = base
        // Where a message's action bar may go (MessageMenu): this chat, not the whole screen.
        .coordinateSpace(.named(MessageMenu.area))
        .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { menu.areaWidth = $0 }
        .frame(maxWidth: .infinity)
        .background(Theme.pageBackground)
        .background {
            if backgroundActivity {
                Color.clear.accessibilityElement().accessibilityIdentifier("background-activity-page")
            }
        }
        .stackSegment()
        #if os(iOS)
        .environment(\.chatWideWidth, wideWidth)
        .modifier(ChatDuoExtrasModifier(
            key: key,
            shownKey: shownKey,
            session: session,
            store: store,
            duoExtras: duoExtras,
            pane: $pane,
            style: style
        ))
        .stackSegment()
        #endif
        return applyChatSurfaceChrome(beforeHeader)
    }

    @inline(never) func applyChatSurfaceChrome(_ base: AnyView) -> AnyView {
        let navReady = base
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            // Agents chats draw their own header (devChrome) so it can follow the scroll; the assistant's floats over the
            // chat (AssistantTopBar, drawn by AssistantView over this page and the new-conversation page). Where the system
            // puts bars down the side (iPhone Duo), an Agents chat hands its actions to it instead: they go in that column.
            .toolbarVisibility(backgroundActivity || sideBars ? .visible : .hidden, for: .navigationBar)
            .navigationBarBackButtonHidden(backgroundActivity || (sideBars && !systemBack))
            .pageToolbar { if sideBars { sideBarItems } }
            // The system draws that bar's title over the content, not in the column: a second title right above the
            // header's own. Removed while the header shows its title; while typing the header is only fog, and the
            // system's title names the session.
            .toolbar(removing: sideBars && !composerTyping ? .title : nil)
            .readsVerticalBars($barsVertical)
            .stackSegment()
        return applyChatSurfaceHeader(navReady)
    }

    @inline(never) func applyChatSurfaceHeader(_ base: AnyView) -> AnyView {
        base
            .overlay(alignment: {
                #if os(iOS)
                style == .dev && compactFloatingActive ? .topLeading : .top
                #else
                .top
                #endif
            }()) {
                #if os(iOS)
                // Only suppress the outer header overlay while the side-by-side workspace split owns a chat-column-scoped
                // header (`pane != .chat && horizontalSizeClass == .regular`); single-pane chats (including portrait and
                // compact/outer displays) render `devChrome`/`sideHeader` at its exact original overlay site.
                if style == .dev, !(horizontalSizeClass == .regular && pane != .chat) {
                    if compactFloatingActive {
                        agentCompactFloatingTopBar()
                    } else if sideBars {
                        sideHeader
                    } else {
                        devChrome.modifier(BesideStatusBar())
                    }
                }
                #else
                if style == .dev { if sideBars { sideHeader } else { devChrome } }
                #endif
            }
            #if os(iOS)
            // On unfolded Duo / iPad regular width (`columns == .detailOnly` portrait), replacing `conversationPage` with
            // an Agent `ChatView` root can leave UIKit's `UINavigationBar` frame uncollapsed (~106 pt ghost safe-area inset)
            // despite `.toolbarVisibility(.hidden, for: .navigationBar)`. Collapse it via `HiddenNavBarBridge`.
            .background {
                if style == .dev, horizontalSizeClass == .regular, !backgroundActivity, !sideBars {
                    HiddenNavBarBridge(
                        delays: HiddenNavBarBridge.chatDelays,
                        requireSingleViewController: false
                    )
                }
            }
            #endif
            #if os(iOS)
            // Under vertical side bars in a split, clear the navigation bar's phantom top container safe area so
            // `sideHeader` starts deterministically at `sideHeaderTopInset + AssistantTopBar.topInset` (matching
            // `AssistantView.pinDuoSideTop` and the left sidebar baseline without UIKit bar inset fights or clipping).
            .ignoresSafeArea(.container, edges: pinsSideTop ? .top : [])
            // The open iPhone Duo upright has room for the header's bar beside the status bar, as the Assistant's (#7682).
            // Not beside a workspace, whose chat column ends before the clock, nor in a task's sheet.
            .readsStatusBarRow(enabled: style == .dev && UIDevice.current.userInterfaceIdiom == .phone
                && horizontalSizeClass == .regular && pane == .chat && host == nil && !sideBars && !backgroundActivity)
            #endif
            .stackSegment()
    }

    /// The closeout the header's card shows (#3612, `CloseoutCard`): a stopped agent's own account of its work, on its
    /// own chat (not a subagent's, not an assistant conversation).
    var shownCloseout: Closeout? {
        guard style == .dev, pane == .chat, viewing == nil, let session, !session.assistant else { return nil }
        return session.shownCloseout
    }

    /// The card, at most a share of the page tall (as the workflow section): the conversation stays under it.
    @ViewBuilder var closeoutCard: some View {
        if let closeout = shownCloseout {
            // Reads `footerRoom.height` in a child view so keyboard height changes never redraw `ChatView.body` (#32101).
            ChatCloseoutCardSlot(key: key, closeout: closeout, artifacts: session?.work?.artifacts ?? [],
                                 room: footerRoom, startsOpen: !hasWorkflows)
        }
    }

    /// A workflow runs in the background (#2935), or one just ended: its section shows (only in the chat pane).
    var hasWorkflows: Bool { pane == .chat && !(session?.shownWorkflows().isEmpty ?? true) }

    /// 「后台 workflow」 above the subagents: a card per running workflow, its phases, progress and agents; an agent opens
    /// here like a subagent (its `session_id` reads as one). Beside the side bars the header never folds: the cards are
    /// their heads until tapped.
    @ViewBuilder var workflowBar: some View {
        if hasWorkflows, let session {
            ChatWorkflowBarSlot(runs: session.shownWorkflows(), room: footerRoom, compact: sideBars) { a in
                openWorkflowAgent(a)
            }
        }
    }

    /// One of a workflow's agents, opened here like a subagent (its `session_id` reads as one).
    func openWorkflowAgent(_ a: WorkflowAgent) {
        guard let sid = a.sessionID else { return }
        view(Subagent(id: a.id, sessionID: sid, type: "workflow", description: a.label, running: a.running,
                      background: true, startedAt: a.startedAt, updatedAt: a.updatedAt, lastText: a.lastText))
    }



    #if os(iOS)
    var compactFloatingInputs: CompactFloatingChromeInputs {
        let s = session
        let autoResumeStopped = s?.isStopped == true && canAutoResumeStopped()
        let hasBlockingCard = !pendingCards.isEmpty
            || dock.trayOpen
            || (s?.isStopped == true && !autoResumeStopped)
            || s?.isTerminalOnly == true
            || (s?.canSend == false && !autoResumeStopped && s?.sourceSubtitle != nil)
            || (s == nil && model.missingSessionReason(key) != nil)
        return CompactFloatingChromeInputs(
            preferenceEnabled: compactFloatingChrome,
            isCompactWidth: horizontalSizeClass == .compact,
            isBackgroundActivity: backgroundActivity,
            isViewingSubagent: viewing != nil,
            isInVoiceCall: model.voice?.isLive(on: key) ?? false,
            isHostedSheet: host != nil,
            isChatPane: pane == .chat,
            isPickMode: pick.on,
            isSideBars: sideBars,
            isFocused: composerTyping,
            hasDraft: floatingChrome.hasDraft,
            hasAttachments: floatingChrome.hasAttachments,
            isDictating: floatingChrome.isDictating,
            hasMentionMenu: mentionOpen,
            hasBlockingFooterContent: hasBlockingCard,
            attachPresented: floatingChrome.isAttachPresented
        )
    }

    var compactFloatingActive: Bool { compactFloatingInputs.isEligible }

    var compactFloatingCollapsed: Bool {
        floatingChrome.state.isCollapsed(for: compactFloatingInputs)
    }

    @inline(never) func handleCompactFloatingDrag(delta: CGFloat) {
        guard compactFloatingActive, scratch.userDragging, delta != 0 else { return }
        let inputs = compactFloatingInputs
        var next = floatingChrome.state
        if next.recordDrag(delta: delta, userDragging: true, inputs: inputs) {
            withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.layout) {
                floatingChrome.state = next
            }
        } else if next != floatingChrome.state {
            floatingChrome.state = next
        }
    }

    @inline(never) func settleCompactFloatingIfIdle() {
        guard compactFloatingActive else { return }
        let inputs = compactFloatingInputs
        withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.layout) {
            _ = floatingChrome.state.handleFocusOrDraftSettled(inputs: inputs)
        }
    }

    /// Compact bottom-right floating action capsule + working Stop button + independent circular ↓ scroll-to-bottom button.
    @inline(never) func compactFloatingBottomOverlay() -> AnyView {
        let s = session
        let isWorking = status.isActive
        let canInterrupt = s?.canInterrupt == true
        let showTerminal = style == .dev && s?.canTerminal == true
        let queuedCount = (s?.queued ?? []).count
        let showScroll: Bool = {
            #if DEBUG
            arrowShows || UserDefaults.standard.bool(forKey: "compactFloatingShowScrollDown")
            #else
            arrowShows
            #endif
        }()
        return CompactFloatingBottomCluster(
            isWorking: isWorking,
            canInterrupt: canInterrupt,
            showTerminal: showTerminal,
            queuedCount: queuedCount,
            showScrollToBottom: showScroll,
            onStop: {
                Haptics.tap()
                Task { await model.interrupt(key) }
            },
            onAttach: {
                withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.layout) {
                    floatingChrome.expandAndAttach()
                }
            },
            onTerminal: { openTerminal() },
            onDictate: {
                withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.layout) {
                    floatingChrome.expandAndDictate()
                }
            },
            onExpand: {
                Haptics.tap()
                withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.layout) {
                    floatingChrome.expandAndFocus()
                }
            },
            onScrollToBottom: jumpToEnd
        )
        .padding(.trailing, Theme.Space.m)
        .padding(.bottom, Theme.Space.s)
        .transition(.scale(scale: 0.92, anchor: .bottomTrailing).combined(with: .opacity))
        .stackSegment()
    }

    @inline(never) func compactFloatingObservers() -> AnyView {
        CompactFloatingDraftObserver(
            key: key,
            controller: floatingChrome,
            onDraftOrAttachmentSettled: { settleCompactFloatingIfIdle() }
        )
        .onChange(of: model.composerFocus == key) { _, wantsFocus in
            if wantsFocus {
                withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.layout) {
                    floatingChrome.expandAndFocus()
                }
            }
        }
        .onChange(of: floatingChrome.isAttachPresented) { _, presented in
            if !presented { settleCompactFloatingIfIdle() }
        }
        .onChange(of: floatingChrome.isDictating) { _, active in
            if !active { settleCompactFloatingIfIdle() }
        }
        #if DEBUG
        .task(id: key) {
            if UserDefaults.standard.bool(forKey: "compactFloatingExpand") {
                try? await Task.sleep(for: .milliseconds(700))
                if !Task.isCancelled {
                    withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.layout) {
                        floatingChrome.expandAndFocus()
                    }
                }
            }
        }
        #endif
        .stackSegment()
    }
    #else
    var compactFloatingActive: Bool { false }
    var compactFloatingCollapsed: Bool { false }
    #endif

    /// The finger lifted: never stay half folded. At the newest the chrome folds (the page is all chat); elsewhere
    /// it goes to whichever end is nearer.
    func settleChrome() {
        guard style == .dev, pane == .chat else { return }
        let full = chrome.maxCollapse
        if chrome.offset < 40 {
            hideChrome()
        } else if chrome.collapse > 0, chrome.collapse < full {
            chrome.fold(to: chrome.collapse > full / 2 ? full : 0, animation: Theme.Motion.layout)
        }
    }

    func hideChrome() {
        guard style == .dev, pane == .chat, chrome.collapse < chrome.maxCollapse else { return }
        chrome.fold(to: chrome.maxCollapse, animation: Theme.Motion.layout)
        overviewUI.showOverview = false
    }

    func showChrome() {
        scratch.lastActivity = .now // shown on purpose: give it the full idle time before folding again
        guard chrome.collapse > 0 else { return }
        chrome.fold(to: 0, animation: Theme.Motion.layout)
    }

    @inline(never) func headerContextRow(tabs: Bool, activity: Bool, mode: Session?, sides: SideSessions) -> AnyView {
        contextRow(tabs: tabs, activity: activity, mode: mode, sides: sides)
            .padding(.horizontal, Theme.Space.m)
            .padding(.bottom, Theme.Space.xs)
            .stackSegment()
    }

    @inline(never) func headerGoal(_ goal: GoalInfo) -> AnyView {
        GoalBar(goal: goal)
            .padding(.horizontal, Theme.Space.l)
            .padding(.bottom, Theme.Space.s)
            .stackSegment()
    }

    @inline(never) func headerWorkflows() -> AnyView {
        workflowBar
            .padding(.horizontal, Theme.Space.l)
            .padding(.bottom, Theme.Space.s)
            .stackSegment()
    }

    @inline(never) func headerCloseout() -> AnyView {
        closeoutCard
            .padding(.horizontal, Theme.Space.l)
            .padding(.bottom, Theme.Space.s)
            .stackSegment()
    }

    @inline(never) func headerPorts(_ ports: [ListeningPort]) -> AnyView {
        SessionPortChips(machine: key.machineRef, ports: ports)
            .padding(.horizontal, Theme.Space.l)
            .padding(.bottom, Theme.Space.s)
            .stackSegment()
    }

    @inline(never) func headerStatus() -> AnyView {
        Group {
            if host == nil {
                statusLine
                    .padding(.horizontal, Theme.Space.page)
                    .padding(.bottom, Theme.Space.sm)
            } else {
                hostedAgentStrip
            }
        }
        .stackSegment()
    }

    /// Web sources extracted from completed turns' collapsed web tool calls (Super Rule 2 preserved).

    /// The composer floats over the conversation as one Liquid Glass capsule (#27743): a chat on the shell's composer in
    /// a glass style, an Agents chat or the Assistant's (where the tab bar stands under it). The list then runs on under
    /// the whole footer, the tab bar and the home indicator. Its newest end reserves that same space so the
    /// last message rests clear above the first control, even as the footer grows.
    var floatsComposer: Bool {
        usesShellComposer && !backgroundActivity && viewing == nil
            && StyleSpec.current.components != .beautiful && StyleSpec.current.usesGlass
    }

    /// Resting bottom clearance from the physical screen bottom edge on unfolded iPhone Duo in landscape when no
    /// docked software keyboard is visible; `nil` on every other device/posture and while typing with an on-screen keyboard.
    var duoLandscapeBottomClearance: CGFloat? {
        #if os(iOS)
        guard let safeBottom = duoExpandedSafeBottom,
              split?.drawer != true,
              host == nil,
              !KeyboardState.shared.isUp else { return nil }
        return DuoExpandedBottomLayout.restingBottomClearance(windowSafeBottom: safeBottom)
        #else
        return nil
        #endif
    }

    var underFooter: CGFloat {
        if floatsComposer {
            return DuoExpandedBottomLayout.floatingUnderFooter(
                footerHeight: footerRoom.footer,
                paneSafeBottom: paneSafeBottom,
                ignoresContainerBottomSafeArea: duoLandscapeBottomClearance != nil
            )
        }
        return Self.underFooterHeight(isAssistant: style == .assistant,
                               backgroundActivity: backgroundActivity,
                               viewing: viewing != nil,
                               inVoiceCall: model.voice?.isLive(on: key) ?? false,
                               dockShowing: dock.isShowingCard,
                               trayOpen: dock.trayOpen)
    }

    /// A lone glass composer floats freely. With status rows, finish the fade above the first control
    /// and keep the entire overlap opaque so images cannot reappear between pills or under the field.
    static func footerFog(under: CGFloat, floatsComposer: Bool, hasStatusRows: Bool, layout: ChatLayout = .off) -> FooterFog? {
        let height = newestGap(for: layout) + under
        if floatsComposer {
            guard hasStatusRows else { return nil }
            return FooterFog(height: height, solid: under)
        }
        return FooterFog(height: height, solid: under > 0 ? underDockSolid : 0)
    }

    /// An Agents chat whose actions are in the system's side column (no header of its own).
    /// Including `split?.sideBars == true` keeps `sideBars` and `pinsSideTop` settled from the first frame inside a
    /// vertical-bar split and prevents transient flips if `toolbarVerticalEdge` resets during interactive transitions (#12777).
    var sideBars: Bool { style == .dev && (barsVertical || split?.sideBars == true) }

    /// Under side bars in a split (the open Duo on its side) the page starts `Theme.Space.xl` from the top whatever its
    /// navigation bar holds. The bar holds nothing across the top (its actions are in the side column, its title is
    /// removed) but, with the column folded, the system's Show Sidebar, and that row pushed the header and the chat 58 pt
    /// down. The empty bar put the page `Theme.Space.xl` down, so with the column out nothing moves; folded, the sidebar's
    /// button is the side column's first item (`sideBarItems`, #11636). Not while typing: the bar then shows the system's
    /// title over the content, and the header is only fog. Not in a hosting sheet, which has a bar of its own.
    var pinsSideTop: Bool {
        #if os(iOS)
        sideBars && split?.sideBars == true && host == nil && !composerTyping
        #else
        false
        #endif
    }

    /// Under side bars, a page pushed onto another, on its chat: Back is the system's own (#9971). It does what ours does
    /// there (one page back), the system puts it at the top of the side column, and only with it does iOS's swipe back
    /// from anywhere on the page work: UIKit gives that swipe no touch on a page that hides the system's Back. Ours stays
    /// where it does something else: files / Git back to the chat, a sheet's ✕.
    var systemBack: Bool {
        guard sideBars, pane == .chat, !hidesBack, !backShowsList else { return false }
        if let host { return !host.closes }
        return split?.isFirstPage != true
    }

    /// A root picked in the Sidebar layout under `DuoLeadingIconRail`: the leading rail opens the sidebar, so the chat
    /// omits its own duplicate sidebar button.
    var railOpensSidebar: Bool {
        #if os(iOS)
        leadingRail && backShowsList
        #else
        false
        #endif
    }

    /// The header's other half while its buttons are in the side column: the title (a tap shows the session's info),
    /// and when there are any the space's other agents, a /loop or background work and subagents. It stays put, but
    /// while the keyboard is up on the composer it is only the fog: iPhone Duo's inner display on its side has about
    /// 390pt over the keyboard, and the title, the tabs and the mode chips over the box left no row of the chat
    /// (2026-11-04). The system's title over the content says which session it is then (it is removed while the
    /// header shows its own).
    /// Top inset applied directly inside `sideHeader` when `pinsSideTop` clears the container's top safe area,
    /// matching `AssistantView.pinDuoSideTop` (`Theme.Space.s`) so Persona and Agent capsules align flush with the
    /// left sidebar's Assistant header (`y ≈ 10 pt`) without clipping or drifting low.
    var sideHeaderTopInset: CGFloat {
        #if os(iOS)
        pinsSideTop ? Theme.Space.s : 0
        #else
        0
        #endif
    }

    /// The agent whose permission mode ends row two (#3719): one with a mode to see or change
    /// (`SessionModes.showsInHeader`). Not on a hosted page, whose header stays one row (#3255), nor in the folded bar.
    var headerModeSession: Session? {
        guard host == nil, let s = session, SessionModes.showsInHeader(s) else { return nil }
        return s
    }

    /// Host/read-only switch override for stopped Claude sessions; returns nil for live sessions so live headers
    /// never read machine heartbeat state (P5).
    var headerModeAllowSwitch: Bool? {
        guard let s = headerModeSession, s.canEditStoppedClaudeModes else { return nil }
        return model.canEditStoppedClaudePermissionOrEffort(
            s,
            readOnly: viewing != nil || backgroundActivity || editBranches.viewingHistory
        )
    }


    /// The header's third row (`HeaderStatusLine`): what its subagents are doing, when that is worth a line.
    @ViewBuilder var statusLine: some View {
        if let status = HeaderStatus.pick(subagents, viewing: viewing) {
            HeaderStatusLine(status: status, open: { a in
                overviewUI.openDetail(.embedded(parent: key, agent: a), fromOverview: false)
            }, openAll: {
                Haptics.tap()
                overviewUI.openOverview(focus: .subagents)
            })
        }
    }

    /// Hosted (a task's sheet, #3255), which this header's redesign leaves as it was: Main Agent and a chip per running
    /// subagent, with "All subagents" for the rest.
    @ViewBuilder var hostedAgentStrip: some View {
        let all = subagents
        if !all.isEmpty {
            AgentStrip(agents: all.filter { $0.running || $0.id == viewing?.id }, all: all, viewing: viewing?.id) { a in view(a) }
        }
    }


    /// The first page of a split's detail column, on the chat: nothing to go back to (the list is beside it, or
    /// `DuoLeadingIconRail` already hosts the sidebar toggle on the leading edge).
    var hidesBack: Bool {
        #if os(iOS)
        return host == nil && split?.isFirstPage == true && (split?.listHidden != true || leadingRail) && pane == .chat
        #else
        return host == nil && split?.isFirstPage == true && split?.listHidden != true && pane == .chat
        #endif
    }
    /// The split's first page with its list column closed: ‹ brings the list back. There is nothing to go back to, and
    /// with this page's own header no system button to open the list (the iPad; the open Duo upright without a leading rail).
    var backShowsList: Bool {
        #if os(iOS)
        return host == nil && split?.isFirstPage == true && split?.listHidden == true && !leadingRail && pane == .chat
        #else
        return host == nil && split?.isFirstPage == true && split?.listHidden == true && pane == .chat
        #endif
    }

    /// The header's leading button: back to the chat from files / Git; on the chat ‹, or a hosting page's ✕ / ‹.
    /// A root picked in the list, with the list closed (#8603): the sidebar's button, as on the main conversation, not a ‹
    /// that opened the sidebar. Only a page pushed from inside another has ‹.
    var backSymbol: String {
        if backShowsList { return split?.drawer == true ? Theme.Icon.sidebarMenu : Theme.Icon.sidebar }
        return pane == .git || pane == .files ? Theme.Icon.back : host?.leaveSymbol ?? Theme.Icon.back
    }
    var backLabel: String {
        if backShowsList { return String(localized: "Show Sidebar") }
        return pane == .git || pane == .files ? String(localized: "Back [Task Sheets 572cf4]") : host?.leaveLabel ?? String(localized: "Back [Task Sheets 572cf4]")
    }


}

/// What the closeout card's detail read follows: the chat and the closeout as the list has it.
private struct CloseoutRead: Equatable {
    var key: SessionKey
    var closeout: Closeout
}


/// Reads `FooterRoom.height` only when a closeout card is shown so keyboard resizes never redraw `ChatView.body` (#32101).
struct ChatCloseoutCardSlot: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let closeout: Closeout
    let artifacts: [WorkArtifact]
    let room: FooterRoom
    let startsOpen: Bool

    var body: some View {
        CloseoutCard(closeout: closeout, artifacts: artifacts,
                     maxHeight: room.height > 0 ? room.height * Theme.Size.workflowShare : nil,
                     startsOpen: startsOpen)
            // A list row carries only where the closeout stands; what changed and what was verified come with
            // the session's own read. One that arrived without them (a list push after the chat opened) is read again.
            .task(id: CloseoutRead(key: key, closeout: closeout)) {
                if closeout.did == nil, closeout.verified == nil { await model.refreshSessionDetail(key) }
            }
    }
}

/// Reads `FooterRoom.height` only when a workflow section is shown so keyboard resizes never redraw `ChatView.body` (#32101).
struct ChatWorkflowBarSlot: View {
    let runs: [WorkflowRun]
    let room: FooterRoom
    let compact: Bool
    let onOpenAgent: (WorkflowAgent) -> Void

    var body: some View {
        WorkflowSection(runs: runs,
                        maxHeight: room.height > 0 ? room.height * Theme.Size.workflowShare : nil,
                        compact: compact, open: onOpenAgent)
    }
}


/// How far the Agents header is folded (0 = open, maxCollapse = just the slim bar). Written on every scroll frame
/// (`fold(to:animation:)`), read only by `ChromeHeader`, so following the finger redraws the header and nothing else.
@Observable
final class ChatChrome {
    static let compactHeight: CGFloat = Theme.Size.slimBar
    private(set) var collapse: CGFloat = 0
    /// Between its ends: under the finger, or animating to one until that animation is done. Changes at a fold's start
    /// and end, not on its frames. The screenshot banner is out of sight meanwhile (`ChromeBar`, #21246).
    private(set) var moving = false
    /// The latest fold: an animation's completion only ends the move it started.
    @ObservationIgnored private var foldCount = 0
    /// The open header's height under the safe area's top, measured: what the page leaves it. All of it, but where its bar
    /// shares the status bar's row (`lift`).
    var height: CGFloat = 0
    /// How far the header is drawn above the safe area's top (`StatusBarRow.lift`, the open iPhone Duo upright); 0 elsewhere.
    var lift: CGFloat = 0
    /// The slim bar's height under the safe area's top: none where it fits in the status bar's row.
    var slimHeight: CGFloat { max(Self.compactHeight - lift, 0) }
    /// The list's offset (0 = newest), kept for deciding where to settle.
    @ObservationIgnored var offset: CGFloat = 0
    var maxCollapse: CGFloat { max(0, height - slimHeight) }
    /// How tall the header is drawn as it is folded now (`ChromeHeaderStack`); 0 until it is measured.
    var shownHeight: CGFloat {
        height > 0 ? max(height - min(max(collapse, 0), maxCollapse), slimHeight) : 0
    }
    /// The header's height once a landing has settled: the slim bar.
    var settledHeight: CGFloat { slimHeight }

    /// Folds the header to `value`: as the finger goes (no animation), or animated there. Already there, nothing
    /// changes: a move under way ends as it would have.
    func fold(to value: CGFloat, animation: Animation? = nil) {
        guard value != collapse else { return }
        foldCount &+= 1
        let fold = foldCount
        guard let animation else {
            collapse = value
            setMoving(value > 0 && value < maxCollapse)
            return
        }
        setMoving(true)
        withAnimation(animation, completionCriteria: .removed) { collapse = value } completion: { [weak self] in
            guard let self, self.foldCount == fold else { return }
            self.setMoving(self.collapse > 0 && self.collapse < self.maxCollapse)
        }
    }

    private func setMoving(_ value: Bool) {
        if moving != value { moving = value }
    }
}

/// The open header slides up under a shrinking clip while the slim bar fades in over it: one continuous motion,
/// driven by `chrome.collapse` (the finger, or a short animation when it settles).
struct ChromeHeader<Full: View, Compact: View>: View {
    var chrome: ChatChrome
    /// Whether this header owns the top of the screen (false when hosted inside a sheet).
    var allowPhoneStatusBarMark: Bool = true
    /// Any touch on the header (switching agents, scrolling the strip): it stays open while in use.
    var touched: () -> Void
    @ViewBuilder var full: () -> Full
    @ViewBuilder var compact: () -> Compact
    /// Settings › Appearance & Display › Persona Banner in Screenshots (#9508).
    @StoredValue(ScreenshotBannerPrefs.enabledKey) private var screenshotBanner = ScreenshotBannerPrefs.enabledByDefault

    /// The open header and its slim bar: its own view, so the fold is read where it is drawn, not by this one at every
    /// step of a fold.
    private var header: some View {
        ChromeHeaderStack(chrome: chrome, full: full, compact: compact)
    }

    var body: some View {
        #if os(iOS)
        if ScreenshotBanner.wrapsBarReplacement(screenshotBanner) {
            // Non-phone iOS (iPad): with the screenshot banner on (#9508) the bar is in the capture layer with the
            // banner under it (`ChromeBar`). The header stands on the page's color and its material, opaque: what
            // scrolls under it does not show through, and in a capture the banner stands on it.
            header
                .background(alignment: .top) { ChromeBackdrop().ignoresSafeArea(edges: .top) }
                .contentShape(.rect)
                .simultaneousGesture(DragGesture(minimumDistance: 0).onChanged { _ in touched() })
        } else {
            // iPhone keeps the original top bar intact and only adds the centered status-bar screenshot mark in
            // captures when the switch is on (`phoneScreenshotStatusBarMark`).
            plain.phoneScreenshotStatusBarMark(visible: allowPhoneStatusBarMark) {
                Theme.pageBackground
            }
        }
        #else
        plain
        #endif
    }

    /// The header as it always was (on iOS, opaque column-scoped TopFog covering the full open or folded header).
    private var plain: some View {
        header
            #if os(iOS)
            .background(alignment: .top) {
                DuoColumnTopFog(surfaceColor: Theme.pageBackground, solid: nil, fade: Theme.Space.xl, opaqueSolid: true)
            }
            #else
            .background(.bar, ignoresSafeAreaEdges: .top)
            #endif
            .simultaneousGesture(DragGesture(minimumDistance: 0).onChanged { _ in touched() })
    }
}

/// What the Agents header stands on with the screenshot banner on (#9508): the page's color and the bar's material over
/// it, opaque, under the whole header and under its bar in the capture layer alike.
private struct ChromeBackdrop: View {
    var body: some View {
        ZStack { Theme.pageBackground; Rectangle().fill(.bar) }
    }
}

/// The Agents header's bar: the open header's two rows (back, the title and ⋯; the space's tabs and its activity) and
/// the slim bar. With the screenshot banner on (#9508) it goes into the capture layer, the banner under it: a screenshot
/// has the banner where the bar is. Only the bar: the rows under it (the goal, the workflows, a closeout, ports, the
/// subagents' line) stay in screenshots as the screen has them. The whole header went in before, and a screenshot of an
/// open header with a workflow showed a blank block as tall as the header with the banner in its middle (#21246). The
/// banner needs no backdrop of its own: in a capture it stands on the header's (`ChromeBackdrop`). Its own hosting view
/// takes the bar's touches, so it watches them for the header too (`touched`). The banner is drawn only while the header
/// is at rest (`ChatChrome.moving`): folding fades the bar's hosting view as a whole, its opaque backdrop with it, and
/// the banner under it showed through on screen (a ghost of the face and the repository in the bar as it folded).
struct ChromeBar: ViewModifier {
    @Environment(\.statusBarRow) private var statusRow
    let chrome: ChatChrome
    var touched: () -> Void
    @StoredValue(ScreenshotBannerPrefs.enabledKey) private var screenshotBanner = ScreenshotBannerPrefs.enabledByDefault

    func body(content: Content) -> some View {
        #if os(iOS)
        if ScreenshotBanner.wrapsBarReplacement(screenshotBanner) {
            content
                .contentShape(.rect)
                .simultaneousGesture(DragGesture(minimumDistance: 0).onChanged { _ in touched() })
                .screenshotBanner {
                    ChromeBackdrop()
                } bannerBackdrop: {
                    Color.clear
                } banner: {
                    ChromeBanner(chrome: chrome, beside: statusRow)
                }
        } else {
            content
        }
        #else
        content
        #endif
    }
}

/// The header's banner, only while it is at rest (`ChromeBar`): its own view, so a fold starting or ending draws it
/// again and nothing else.
private struct ChromeBanner: View {
    let chrome: ChatChrome
    var beside = StatusBarRow.none

    var body: some View {
        // In the status bar's row it stands beside the clock, not in the middle of the bar's two rows.
        ScreenshotBannerContent(row: beside == .none ? nil : (AssistantTopBar.topInset, Theme.Size.tapTarget), beside: beside)
            .opacity(chrome.moving ? 0 : 1)
            .animation(nil, value: chrome.moving)
    }
}

/// The open header and its slim bar, folded as far as the chat has scrolled (`ChromeHeader`).
private struct ChromeHeaderStack<Full: View, Compact: View>: View {
    @Environment(\.statusBarRow) private var statusRow
    var chrome: ChatChrome
    @ViewBuilder var full: () -> Full
    @ViewBuilder var compact: () -> Compact

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ChromeHeader")
        #endif
        let maxC = chrome.maxCollapse
        let c = min(max(chrome.collapse, 0), maxC)
        let p = maxC > 0 ? c / maxC : 0 // 0 open … 1 folded
        ZStack(alignment: .top) {
            ChatRegion(name: "ChromeFull.body", content: full)
                .fixedSize(horizontal: false, vertical: true)
                .onGeometryChange(for: CGFloat.self) { [lift = statusRow.lift] in max(0, $0.size.height - lift) } action: { chrome.height = $0 }
                .offset(y: -c)
                .opacity(Double(1 - min(1, p * 1.5)))
                .allowsHitTesting(p < 0.5)
                .modifier(GoneWhen(gone: p * 1.5 >= 1, height: chrome.height + chrome.lift))
            // Not there at all until it starts to show (it is clear below half way).
            if p > 0.5 {
                ChatRegion(name: "ChromeCompact.body", content: compact)
                    .opacity(Double(max(0, (p - 0.5) * 2)))
            }
        }
        .frame(height: c > 0 && chrome.height > 0 ? chrome.shownHeight + chrome.lift : nil, alignment: .top)
        .onChange(of: statusRow.lift, initial: true) { _, lift in chrome.lift = lift }
        .modifier(ChromeClipWhenFolding(folding: c > 0))
    }
}

/// The slim bar's height; in the status bar's row all of it, its buttons centred on the clock.
struct SlimBarHeight: ViewModifier {
    @Environment(\.statusBarRow) private var row

    func body(content: Content) -> some View {
        content
            .padding(.top, row.lift > 0 ? AssistantTopBar.topInset : 0)
            .frame(height: max(ChatChrome.compactHeight, row.lift), alignment: row.lift > 0 ? .top : .center)
    }
}

private struct ChromeClipWhenFolding: ViewModifier {
    var folding: Bool

    @ViewBuilder func body(content: Content) -> some View {
        if folding { content.clipped() } else { content }
    }
}

/// The open header once it has faded out: gone from the tree, so its buttons leave VoiceOver and XCUITest.
/// `accessibilityHidden` alone was not enough (its back and ⋯ are glass, UIKit): slid up under the clip, its Back sat in
/// the status bar's band, invisible, "hittable", and a tap there went nowhere.
/// On iOS a clear placeholder of its last measured height takes its place (folding reads that height). It was a
/// `.hidden()` copy of the header: another identity, so every fold built the whole header again, its glass and the
/// agents' tabs, and every unfold once more (#9103). Now folding only drops it and unfolding builds it once. While
/// folded its height is not measured; it is again as soon as it opens.
/// On the Mac it only leaves VoiceOver: it is already clear and takes no clicks there (`allowsHitTesting`), and
/// swapping it for a hidden copy cost 71–82 ms of hitches a second scrolling a chat up and down, 9–29 without (#1337).
private struct GoneWhen: ViewModifier {
    var gone: Bool
    /// The open header's measured height (`ChatChrome.height`).
    var height: CGFloat

    func body(content: Content) -> some View {
        if gone { Color.clear.frame(height: height) } else { content }
    }
}


extension View {
    /// Hidden but keeping its room, so the title stays centered.
    func noBackWhen(_ hidden: Bool) -> some View {
        opacity(hidden ? 0 : 1).disabled(hidden).accessibilityHidden(hidden)
    }
}

/// The identifier of a chat's leading button while it opens the sidebar (#8603): not the symbol's, so a test tells it
/// from a ‹.
struct SidebarButtonID: ViewModifier {
    var active: Bool
    func body(content: Content) -> some View {
        if active { content.accessibilityIdentifier("chat-sidebar-button") } else { content }
    }
}

