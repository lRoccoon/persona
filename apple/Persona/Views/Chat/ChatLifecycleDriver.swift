import PersonaKit
import PersonaModuleAPI
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif
#if canImport(PersonaAgentSwitch)
import PersonaAgentSwitch
#endif

/// Lifecycle, environment wiring, and background observation drivers for `ChatView`.
extension ChatView {
    struct ChatHandlerSyncKey: Hashable {
        var key: SessionKey
        var shownKey: SessionKey
        var style: ChatStyle
        var hasHost: Bool
        var itemManager: String?
        var backgroundActivity: Bool
        var taskDetailByValue: Bool
        var splitPushID: ObjectIdentifier?
    }

    var handlerSyncKey: ChatHandlerSyncKey {
        ChatHandlerSyncKey(
            key: key,
            shownKey: shownKey,
            style: style,
            hasHost: host != nil,
            itemManager: itemManager,
            backgroundActivity: backgroundActivity,
            taskDetailByValue: taskDetailByValue,
            splitPushID: splitPush.map(ObjectIdentifier.init)
        )
    }

    @inline(never) func syncChatHandlers() {
        actions.set(handlers)
        overviewUI.setHandlers(
            openOutput: { t in
                if let out = t.outputFile { file = FileRef(group: key.group, machineID: key.machineID, path: out, cwd: model.latest(key)?.cwd) }
            },
            showInChat: { target in
                showSubagentInChat(target)
            },
            canShowInChat: { target in
                canShowSubagentInChat(target)
            }
        )
        _ = childOpener.set { [overviewUI] childKey in
            overviewUI.openDetail(.session(childKey), fromOverview: false)
        }
    }

    /// These row and menu actions capture the mounted chat (including its pin). Drop them when its page leaves.
    var releaseChatHandlers: () -> Void {
        { [actions, overviewUI, cardSources, menu] in
            actions.set(.init())
            overviewUI.onOpenOutput = nil
            overviewUI.onShowInChat = nil
            overviewUI.canShowInChat = nil
            cardSources.open = nil
            menu.fork = nil
            menu.selectable = { _ in false }
        }
    }


    @inline(never) func applyChatPageShell(_ base: AnyView) -> AnyView {
        // Every row's memo below (RowMemo) is this chat's: item ids repeat across chats (#372). Outermost, so the
        // sheets this page presents (a tool's detail) are inside it too.
        base
            .background { DismissReader(holder: dismissChat, release: releaseChatHandlers) }
            .background { SessionReviewMenuObserver(style: style, session: session, reviewModel: sessionReview) }
            .environment(\.rowMemoScope, RowMemo.scope(shownKey))
            // A tap on a word of a message looks it up while a text_lookup extension answers (#10977).
            .textLookupSurface(style == .assistant ? "chat" : "agent")
            .environment(\.assistantCardConversation, style == .assistant ? shownKey : nil)
            // Only this chat hands its lifted message to the page (a chat shown in a sheet from it draws its own).
            .environment(\.messageLiftHost, nil)
            // A pressed message, lifted over the whole page with its bar (#603); over the page around it where that
            // floats a bar over the chat (Persona's conversation, `MessageLiftHost`, #3188).
            .liftBlur(menu)
            .stackSegment()
            .overlay { if liftHost == nil { MessageLiftLayer(menu: menu) } }
            .devScreen(style == .assistant ? "assistant-chat" : "chat")
            .onChange(of: handlerSyncKey, initial: true) { _, _ in syncChatHandlers() }
            .onAppear { liftHost?.menu = menu }
            .onDisappear { if liftHost?.menu === menu { liftHost?.menu = nil } }
            .codexTakeoverDialogs(coordinator: takeoverCoordinator) { adopted in
                model.adopt(adopted)
                switchTo(adopted.key)
            }
            .stackSegment()
    }


    @inline(never) func applyChatActivityTasks(_ base: AnyView) -> AnyView {
        // AnyView between stages: the page's modifiers as one type were ~60 levels deep, and the runtime spent
        // about 100 ms building that type's metadata the first time the page drew (cold start, #1337). Each boundary
        // is the same type every time, so nothing below loses its identity or state. Split into sequential
        // `@inline(never)` stages so an unoptimized Debug build never stacks their frames together (#6735, `MainPagesStackTests`).
        base
        .task(id: "\(key.machineID)/\(key.sessionID)|\(session?.cwd ?? "")") { await loadGit() }
        #if canImport(PersonaAgentSwitch)
        .task(id: "\(key.path)|\(session?.isCompleteRow == true)") {
            guard style == .dev else { return }
            if model.agentSwitch.reopen(key, session: session, hubFeatures: model.features(key.group)) {
                await model.refreshSessionDetail(key, force: true)
            }
        }
        .task(id: EngineHistoryController.scopeKey(key: shownKey, history: session?.engineHistory)) {
            guard style == .dev else { return }
            engineHistory.syncScope(key: shownKey, history: session?.engineHistory)
        }
        .background {
            if style == .dev {
                AgentSwitchFollowWatcher(key: key) { next in switchTo(next) }
            }
        }
        #endif
        #if os(iOS)
        .task(id: "\(key.path)|\(session != nil)") { takeAgentMenuDestination() }
        #endif
        // A Workflow call the hub folded into a turn's work (#3436): observed in an isolated background driver from
        // `store.workflowFoldIndex` so `ChatView.body` neither scans `store.items` nor tracks workflow fold churn (#48751).
        .background {
            if viewing == nil, let runs = session?.workflows, !runs.isEmpty {
                ChatWorkflowFoldsDriver(store: store, key: shownKey, runs: runs, model: model)
            }
            ChatSessionPlanDriver(model: model, key: key, store: store)
        }
        .task(id: FeedScope(key: key, manager: feedManager)) {
            guard style == .assistant else { return }
            TasksStore.shared.load(key.sessionID, api: model.api(key.group)?.manager(feedManager))
            if key == model.assistantMain { TasksStore.shared.loadToday(key.sessionID) }
            #if DEBUG
            // `-showTaskDetail <todo id>` / `-showTaskBoard YES`: a task's detail or the board, for screenshots.
            if let id = UserDefaults.standard.string(forKey: "showTaskDetail") {
                // On the Sidebar layout's path (#13156) after the launch's first assistant switch, which empties that path.
                if taskDetailByValue { try? await Task.sleep(for: .seconds(2)) }
                TasksStore.shared.detailTask = id
            }
            if UserDefaults.standard.bool(forKey: "showTaskBoard") { TasksStore.shared.showBoard = true }
            #endif
        }
        // Left alone for a few seconds, the open chrome folds away by itself (the page goes back to being all chat).
        .stackSegment()
        .tabActiveTask(id: style == .dev && pane == .chat) {
            guard style == .dev, pane == .chat else { return }
            scratch.lastActivity = .now
            while !Task.isCancelled {
                try? await Task.sleep(for: .milliseconds(500))
                guard !Task.isCancelled else { return }
                if chrome.collapse == 0, !overviewUI.showOverview, !scratch.userDragging, !Self.somethingPresented,
                   Date.now.timeIntervalSince(scratch.lastActivity) >= Self.chromeIdleSeconds {
                    hideChrome()
                }
            }
        }
        .onChange(of: computerActivity, initial: true) { _, a in if let a { model.computerActivities[a.machine] = a } }
        .onChange(of: pane) { _, p in
            invalidateScrollWork()
            showChrome()
            // The chat's scroll view is rebuilt when you come back to it: start at the latest message.
            if p == .chat {
                scratch.scrollGesture.reset()
                visiblePlanCallID = nil
                position = ScrollPosition(edge: .top)
                settled = false
                setFollow { $0.follow() }
                settleAtEnd()
            }
        }
        // A different chat shown in place: its own cards decide whether another conversation needs you (#4348).
        .onChange(of: key) { _, _ in
            offeredNext = nil
            dock = QuestionDockState()
            scratch.scrollGesture.reset()
            scratch.olderPaging.reset()
            scratch.visibleLines.removeAll()
            visiblePlanCallID = nil
            editBranches.resetForSessionSwitch()
            #if os(iOS)
            menu.clearCopyToast()
            floatingChrome.resetForConversationSwitch()
            #endif
        }
        // Leaving the conversation (another agent shown in place, the page gone, or hidden in the shell: `onTabVisibility`)
        // leaves the phone's voice chat bound to it with the bar back to it at the top, and coming back takes the bar away
        // (docs/assistant/voice.md 6.5; #9887 one button: it no longer ends there).
        .onChange(of: key) { old, new in
            model.voice?.leave(old)
            model.voice?.returned(new)
        }
        .onTabVisibility(appear: { [key, model] in model.voice?.returned(key) }, disappear: { [key, model] in model.voice?.leave(key) })
        // The bar back to this conversation's voice chat tapped over a cover of this page (#9887: a full-screen picture,
        // the terminal): the cover goes, and the page showing again takes the bar away (`VoiceCalls.returnTo`).
        .onChange(of: model.voice?.isReturning(to: key) ?? false) { _, back in if back { closeCovers() } }
        .onChange(of: status) { _, st in if !st.isActive { Task { await loadGit() } } }
        .onChange(of: Self.timelineReloadFingerprint(assistant: style == .assistant,
                                                   backgroundActivity: backgroundActivity,
                                                   viewingBranchHistory: editBranches.viewingHistory,
                                                   policy: hubTimelinePolicy)) { _, _ in
            guard style == .assistant, !backgroundActivity, store.loadedOnce || !store.items.isEmpty else { return }
            let reloadKey = shownKey
            Task { await model.reload(reloadKey) }
            if hubTimelinePolicy != nil {
                TasksStore.shared.refreshTimelineMeta(reloadKey.sessionID, api: model.api(reloadKey.group))
            }
        }
        .stackSegment()
    }


    #if os(iOS)
    /// A page opened from a message covers the main chat even while its underlying view stays mounted.
    var coveredMainChat: Bool? {
        guard replySpeechContext != nil, style == .assistant, !backgroundActivity, key == model.assistantMain else { return nil }
        return link != nil || viewingImages != nil || file != nil || openedKnowledge != nil
            || hubSheet != nil || previewing || planOpen || showAssistantModel || readinessRoute != nil || showTodoDetail
    }
    #endif


    @inline(never) func applyChatEnvironmentAndTasks(_ base: AnyView) -> AnyView {
        base
        .environment(\.openFile, actions.openFile)
        .environment(\.openTurnReview, actions.openTurnReview)
        .environment(\.fileScope, FileScope(machine: key.machineRef, cwd: session?.cwd ?? ""))
        .environment(\.chatImages, store.images)
        .environment(\.viewImages, actions.viewImages)
        .environment(\.imageZoom, imageZoom)
        .environment(\.openTools, openTools)
        .stackSegment()
        // View on a completion notice (#25811): this Agent's background work, in its overview, once the page is up.
        .task(id: key) {
            guard let focus = AppModel.shared.takeOverviewRequest(for: key) else { return }
            try? await Task.sleep(for: .milliseconds(450))
            overviewUI.openOverview(focus: focus)
        }
        .environment(\.openLink, actions.openLink)
        .environment(\.openPort, actions.openPort)
        // Web links open in the in-app sheet (Feishu docs in the native reader); local paths open the machine's file viewer.
        .environment(\.openURL, actions.openURL)
        #if os(iOS)
        .onChange(of: coveredMainChat, initial: true) { _, covered in
            if let covered { replySpeechContext?.chatSheetOpen = covered }
        }
        #endif
        .stackSegment()
    }

    @inline(never) func applyChatLifecycleObservers(_ base: AnyView) -> AnyView {
        base
        .environment(\.attachImage, actions.attachImage)
        .environment(\.loadImage, actions.loadImage)
        .environment(\.loadFullText, actions.loadFullText)
        .environment(\.jumpToCardLine, actions.jumpToCardLine)
        #if os(iOS)
        .environment(\.starredChat, starredChatContext)
        .modifier(ReactionHost(hub: model.link(shownKey.group), key: shownKey, manager: feedManager,
                               history: store.history, enabled: style == .assistant && viewing == nil &&
                                   !backgroundActivity && !editBranches.viewingHistory && editBranches.activeEdit == nil))
        #endif
        #if os(iOS)
        .tabActiveTask(id: directionLinkRequest) {
            if let item = directionLinkRequest { await openDirectionMessageLink(item) }
        }
        .tabActiveTask(id: earlierHistoryRequest) {
            guard earlierHistoryRequest > 0, !store.showingEarlierHistory else { return }
            _ = await model.loadEarlierDirectionHistory(shownKey)
        }
        .tabActiveTask(id: EarlierFeedRead(showing: store.showingEarlierHistory, generation: store.clearGeneration, retry: earlierFeedRequest)) {
            if store.showingEarlierHistory { await loadEarlierDirectionFeed() }
        }
        #endif
        .onAppear(perform: appeared)
        .onChange(of: style.allowsSwipeQuotes(inHorizontalPager: inHorizontalShellPager) && !backgroundActivity,
                  initial: true) { _, enabled in
            if menu.swipeQuotes != enabled { menu.swipeQuotes = enabled }
        }
        // The same chat was already open (the app left on it) when its "Done" notification was tapped: no new entry.
        .onChange(of: model.latestAnswerFor) { _, k in
            guard style == .dev, k == key, entered, takeLatestAnswer() else { return }
            entry = .latestAnswer
            landEntry(currentLines())
        }
        // A hub link to a message of this chat, while it is open (#2696).
        .stackSegment()
        .onChange(of: model.messageJump) { _, _ in
            guard entered, takeMessageJump() else { return }
            landEntry(currentLines())
        }
        // The launcher's list behind this session's model menus (#3754): read once it can switch, kept for a while.
        .task(id: "\(SessionModes.switchesModel(session))|\(SessionModes.launcher(session))") {
            await RunningModelLists.shared.load(key, session)
        }
        // A refused send's Open Terminal: a dialog holds this session's terminal (#3752).
        .onChange(of: model.terminalAsk) { _, ask in
            guard let ask, ask == key else { return }
            model.terminalAsk = nil
            if session?.canTerminal == true { openTerminal() }
        }
        // Going to the background is the last chance before iOS may end the app: a cold relaunch (the dev chat is
        // restored, AppModel.rememberChat) then opens at the same line, not only after leaving the chat.
        .onChange(of: scenePhase) { _, phase in
            #if DEBUG
            if !backgroundActivity, phase == .inactive { scratch.inactiveTransitions += 1 }
            #endif
            if !backgroundActivity, phase == .background { rememberReadPosition() }
        }
        #if os(iOS)
        .onChange(of: questionReadRoute) { _, _ in updateQuestionReads() }
        #endif
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.willTerminateNotification)) { _ in
            rememberReadPosition()
        }
        .onTabVisibility(sceneAware: true, appear: {
            registerScrollCallbacks()
            scratch.presentationActive = true
            scratch.reading.beginVisit()
            if entry != nil { landEntry(currentLines()) }
        }, disappear: {
            scratch.presentationActive = false
            invalidateScrollWork()
            pin.unregisterCallbacks()
            #if DEBUG
            if ScrollTrace.enabled { ScrollTrace.shared.stop(owner: ObjectIdentifier(pin)) }
            #endif
            pinRising = false
            scratch.startMendTask?.cancel()
            scratch.startMendTask = nil
            scratch.missingRowTask?.cancel()
            scratch.missingRowTask = nil
        })
        .onDisappear {
            ChatTrace.shared.note(shownKey, "close")
            #if DEBUG
            ShellTrace.shared.note("chat disappeared \(style == .assistant ? "assistant" : "agents")")
            #endif
        }
        // Kept shell pages do not disappear. Only the visible chat owns its
        // transcript stream; the Agent keeps working on the hub while hidden.
        // Returning subscribes from the retained store's covered sequence.
        .stackSegment()
        .onTabVisibility(appear: {
            model.subscribe(key, by: owner)
            if viewing != nil { model.subscribe(shownKey, by: owner) }
            if !backgroundActivity {
                model.show(key, by: owner)
                model.sawChat(key)
            }
            #if os(iOS)
            updateQuestionReads(shown: true)
            if !backgroundActivity {
                fullPage.document = { fullPageDocument() }
                fullPage.setShown(true)
            }
            #endif
        }, disappear: {
            if !backgroundActivity { rememberReadPosition() }
            #if os(iOS)
            updateQuestionReads(shown: false)
            earlierHistoryRequest = 0
            directionLinkRequest = nil
            store.hideEarlierHistory()
            #endif
            if viewing != nil { model.unsubscribe(shownKey, by: owner) }
            model.unsubscribe(key, by: owner)
            if !backgroundActivity { model.hide(by: owner) }
            #if os(iOS)
            fullPage.setShown(false)
            fullPage.document = nil // it holds this view, whose state holds the page
            #endif
        })
        #if DEBUG && os(iOS)
        // `-fullPagePDF <path>`: once the chat has loaded, writes its Full Page PDF there and the report beside it
        // (<path>.json); `-fullPageMaxHeight <pt>` lowers the height limit (#1609).
        .task(id: "full-page-debug") {
            guard let path = UserDefaults.standard.string(forKey: "fullPagePDF"), !path.isEmpty else { return }
            for _ in 0..<120 where !store.loadedOnce { try? await Task.sleep(for: .milliseconds(250)) }
            try? await Task.sleep(for: .seconds(3))
            var limits = fullPage.limits
            let max = UserDefaults.standard.double(forKey: "fullPageMaxHeight")
            if max > 0 { limits.maxHeight = max }
            if case .success(let pdf) = await fullPage.export(limits: limits) {
                try? pdf.data.write(to: URL(fileURLWithPath: path))
            }
            if let report = fullPage.lastReport, let data = try? JSONEncoder().encode(report) {
                try? data.write(to: URL(fileURLWithPath: path + ".json"))
            }
        }
        #endif
        .onChange(of: session?.needsSeen()) { _, unseen in
            if !backgroundActivity, unseen == true && model.visibleSession == key { model.sawChat(key) }
        }
        .stackSegment()
    }


    // Out of the modifier chain: inline, Swift 6.3 timed out type-checking the Release build.
    var prewarmKey: ChatScratch.WarmKey { .init(store) }

    func prewarmRows() async {
        let chat = store
        let pass = ChatScratch.WarmKey(chat)
        let items = scratch.itemsToPrewarm(in: chat)
        guard !items.isEmpty else { return }
        let scope = RowMemo.scope(pass.session)
        let warm = Task.detached(priority: .utility) { RowMemo.prewarm(items, scope: scope) }
        await withTaskCancellationHandler {
            await warm.value
        } onCancel: {
            warm.cancel()
        }
        guard !Task.isCancelled else { return }
        scratch.finishPrewarm(pass, in: chat)
        askAhead(items, scope: scope)
    }

    /// Asks about the files of messages just read in, before their rows are drawn: a row drawn with the answer never changes
    /// its height for it (#40074). Once the first screen is up and its own rows have asked, so that opening the chat does not
    /// wait for it; not part of the pass, which the next message in cancels.
    func askAhead(_ items: [Item], scope: String) {
        guard let session else { return }
        let files = FileScope(machine: key.machineRef, cwd: session.cwd ?? ""), group = key.group
        Task { [scratch, model, key] in
            let asked = await Task.detached(priority: .utility) { RowMemo.asked(items, scope: scope, limit: FilePresence.aheadMost) }.value
            try? await Task.sleep(for: .seconds(1))
            guard scratch.presentationActive, RowMemo.scope(key) == scope else { return }
            model.filePresence.askAhead(asked, in: files, api: model.api(group))
        }
    }

    /// What covers this page full screen goes (the bar back to its voice chat was tapped, #9887): the picture viewer and
    /// the terminal. Their dismissal shows the page again, which takes the bar away (`VoiceCalls.returned`).
    func closeCovers() {
        if viewingImages != nil { viewingImages = nil }
        if showTerminal {
            showTerminal = false
            resumeOnOpen = false // as its own dismissal does
        }
        if cardTerminal.shown != nil { cardTerminal.close() }
    }

}

/// The chat's actions handed down through the environment (open a file, a link, an image, a subagent…), as closures
/// made once per page that call whatever the page's last render set. A closure written in `body` is a new value on
/// every render and SwiftUI cannot tell it is the same one: every row that reads one (each visible work step reads
/// several) was evaluated again on every push from the hub (2026-10-31, `LiveUpdateTests`).
@MainActor final class ChatActions {
    struct Handlers {
        var openFile: (String) -> Void = { _ in }
        /// A path linked in a message (`PathLinkURL`), at its line.
        var openFileAt: (String, Int?) -> Void = { _, _ in }
        var openLink: (URL) -> Void = { _ in }
        var openPort: (PortLink) -> Void = { _ in }
        var viewImages: (ImageViewing) -> Void = { _ in }
        var attachImage: (UIImage) -> Void = { _ in }
        var loadImage: (String) async -> ImagePayload? = { _ in nil }
        var loadFullText: (String) async throws -> String = { _ in "" }
        var openSubagent: (String) -> Void = { _ in }
        var openWorkflowAgent: (WorkflowAgent) -> Void = { _ in }
        var openPlan: (ChatPlan) -> Void = { _ in }
        var openFold: (Item) async throws -> Void = { _ in }
        var jumpToCall: (String) -> Void = { _ in }
        var jumpToCardLine: (String) -> Void = { _ in }
        var openQuote: (ContextRef) -> Bool = { _ in false }
        /// An app link to one of Persona's pages (`persona://open<path>`, an older `persona://` form, #9926): true when it
        /// opened.
        var openAppLink: (URL) -> Bool = { _ in false }
        var openTurnBranchReview: () -> Void = {}
        var openTurnChangedFile: (TurnChangedFile) -> Void = { _ in }
    }

    private var handlers = Handlers()

    func set(_ h: Handlers) { handlers = h }

    /// A changed file queued to open in `FileViewer` after `ReviewPage` dismisses (avoids simultaneous sheet drop).
    var pendingReviewFallback: (sessionKey: SessionKey, ref: FileRef)?
    private(set) lazy var openFile = FileOpener { [weak self] in self?.handlers.openFile($0) }
    private(set) lazy var openTurnReview = TurnReviewOpener(
        openBranchReview: { [weak self] in self?.handlers.openTurnBranchReview() },
        openChangedFile: { [weak self] in self?.handlers.openTurnChangedFile($0) }
    )
    private(set) lazy var openLink: (URL) -> Void = { [weak self] in self?.handlers.openLink($0) }
    private(set) lazy var openPort: (PortLink) -> Void = { [weak self] in self?.handlers.openPort($0) }
    private(set) lazy var viewImages: (ImageViewing) -> Void = { [weak self] in self?.handlers.viewImages($0) }
    private(set) lazy var attachImage: (UIImage) -> Void = { [weak self] in self?.handlers.attachImage($0) }
    // The async ones run on the main actor, where the handlers are.
    private(set) lazy var loadImage = ImageLoader { @MainActor [weak self] path in
        guard let load = self?.handlers.loadImage else { return nil }
        return await load(path)
    }
    private(set) lazy var loadFullText: (String) async throws -> String = { @MainActor [weak self] id in
        guard let load = self?.handlers.loadFullText else { throw CancellationError() }
        return try await load(id)
    }
    private(set) lazy var openSubagent: (String) -> Void = { [weak self] in self?.handlers.openSubagent($0) }
    private(set) lazy var openWorkflowAgent: (WorkflowAgent) -> Void = { [weak self] in self?.handlers.openWorkflowAgent($0) }
    private(set) lazy var openPlan: (ChatPlan) -> Void = { [weak self] in self?.handlers.openPlan($0) }
    private(set) lazy var openFold: (Item) async throws -> Void = { @MainActor [weak self] item in
        guard let open = self?.handlers.openFold else { return }
        try await open(item)
    }
    private(set) lazy var jumpToCall: (String) -> Void = { [weak self] in self?.handlers.jumpToCall($0) }
    private(set) lazy var jumpToCardLine = CardReplyJumper { [weak self] in self?.handlers.jumpToCardLine($0) }
    private(set) lazy var openQuote: (ContextRef) -> Bool = { [weak self] in self?.handlers.openQuote($0) ?? false }
    /// Web links open in the in-app sheet (Feishu docs in the native reader); anything else as before.
    private(set) lazy var openURL = OpenURLAction { [weak self] url in
        #if os(iOS)
        if let code = CodeCopyURL.parse(url) { // inline code in a reply: copied (#2984)
            CodeCopy.copy(code, said: String(localized: "Copied [Mac Hover 07d6bb]"))
            return .handled
        }
        #endif
        if let ref = PathLinkURL.parse(url) { // a path in a message: the file viewer, at its line
            self?.handlers.openFileAt(ref.path, ref.line)
            return .handled
        }
        if let file = PathLinkURL.local(url) { // an explicit Markdown link to a machine file, absolute or cwd-relative
            self?.handlers.openFileAt(file.path, file.line)
            return .handled
        }
        guard ["http", "https"].contains(url.scheme?.lowercased() ?? ""), let self else {
            // A link to one of Persona's pages written into a message (#9926): handed to the system it came back to
            // `onOpenURL` and went nowhere.
            if self?.handlers.openAppLink(url) == true { return .handled }
            return .systemAction
        }
        handlers.openLink(url)
        return .handled
    }
}



/// Where a work line's or tool run's header is, told to the chat's pin (`workHeadMoved`). Not from Full Page's copies of
/// the lines (#1609): they are off screen, and their positions moved the list the next time a header was tapped.
struct WorkHeadReport: ViewModifier {
    let id: String
    let moved: (String, ChatPin.Spot) -> Void
    @Environment(\.fullPageExport) private var exporting

    func body(content: Content) -> some View {
        if exporting {
            content
        } else {
            content.onGeometryChange(for: ChatPin.Spot.self, of: ChatView.headSpot) { moved(id, $0) }
                #if DEBUG && os(iOS)
                .background { if UnfoldTrace.enabled { DrawnProbe(key: id) } }
                #endif
        }
    }
}


/// The chat list's offset and visible height, watched together (see `scrolled`).
/// Where the list is on the page (`ChatView.chatScroll`): the part over the footer, as the follow, the landings and the
/// navigator take it, and where the list itself ends, which is what moves its rows (`ChatPin.resized`).
nonisolated struct ListFrame: Equatable, Sendable {
    var shown: CGRect
    var edge: CGFloat
}

struct ListScroll: Equatable {
    var offset: CGFloat
    var height: CGFloat
    var x: CGFloat
    /// The content inset at the newest end (the offset there is minus this).
    var top: CGFloat = 0
    var content: CGFloat = 0
    /// What the page shows of the list, over the footer: `height` with the content insets at both ends, which
    /// `containerSize` leaves out. Content no longer than this fits on one screen.
    var shown: CGFloat = 0
    /// The farthest offset the content lets the list rest at, toward the oldest end.
    var farthest: CGFloat = 0
}


struct ChatRegion<Content: View>: View {
    let name: StaticString
    @ViewBuilder var content: () -> Content

    var body: some View {
        #if PERF_SIGNPOST
        let _ = PerfTrace.event(name)
        #endif
        #if DEBUG
        let _ = PerfCount.body("\(name)")
        #endif
        content()
    }
}

struct ChatLiveText: View {
    let store: ChatStore
    /// While the chat holds back what arrives (`Frozen`): the words as they were drawn then. One view either way: drawn
    /// in a branch of its own beside this one (both rows `live`), the frozen words never showed, this view stayed in
    /// the lazy list and went on growing under the finger (2026-11-04, StreamingScrollTests: 9 to 30 pt every delta).
    var held: String?
    var hidesBotmuxSentinel = false
    /// The new conversation layout: the answer streams in the box it settles in (#1666).
    @Environment(\.chatLayout) private var layout
    #if DEBUG
    @Environment(\.streamScrollFixture) private var streamScrollFixture
    #endif

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ChatLiveText")
        #endif
        // Held: the store is not read, so the deltas do not draw this again.
        let text = held ?? store.liveText
        // Held, or the stream over: the words whole, not revealed further (#6651).
        let done = held != nil || store.liveDone
        if !text.isEmpty, !hidesBotmuxSentinel || !BotmuxDisplay.hidesSentinel(text, role: "assistant", mode: .decoded) {
            if layout.on && !layout.reading {
                StreamingText(text: text, done: done)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .chatBoxed(Theme.ChatBox.persona)
                    .chatMark("chat.live")
                    .flippedBack()
                    #if DEBUG
                    .background { liveProbe }
                    #endif
            } else {
                StreamingText(text: text, done: done).chatMark("chat.live").flippedBack()
                    #if DEBUG
                    .background { liveProbe }
                    #endif
            }
        }
    }

    #if DEBUG
    @ViewBuilder private var liveProbe: some View {
        if let fixture = streamScrollFixture {
            ScrollTrace.RowProbe(handoff: fixture.handoff, id: ScrollTrace.Handoff.liveID)
        }
    }
    #endif
}

struct ChatStreamFollow: ViewModifier {
    let store: ChatStore
    let enabled: Bool
    let follow: () -> Void

    func body(content: Content) -> some View {
        let signal = enabled ? Signal(sizeBand: store.liveText.count / 40, populated: store.hasLiveText, finishing: store.liveDone) : nil
        return content.onChange(of: signal) { _, _ in if enabled { follow() } }
    }

    private struct Signal: Equatable {
        let sizeBand: Int
        let populated: Bool
        let finishing: Bool
    }
}

extension ChatView {
    /// The pressed message as a forward: who wrote it and where, its text as this chat holds it (the whole of it read
    /// when it goes, if cut), your own message's pictures, and the same message as a share card.
    static func forwardDraft(_ bar: MessageBarInfo, key: SessionKey, model: AppModel, menu: MessageMenu) -> ForwardDraft {
        let s = model.session(key)
        let items = model.chat(key).items
        let item = items.first { $0.id == bar.id } ?? bar.starItem
        let role: ForwardMessage.Role = bar.isUser ? .user : bar.from != nil ? .other : s?.assistant == true ? .persona : .agent
        let author = bar.from ?? (role == .persona ? "Persona" : s?.agentLabel ?? "Claude")
        let preferTab = s.map { model.prefersHerdrTabName(for: $0) } ?? false
        let primaryTab = s?.displayTabName(preferTab: preferTab)
        let project = s?.assistant == true ? nil : [s?.spaceName, primaryTab != nil ? nil : s?.slotLabel].compactMap { $0 }.joined(separator: " › ")
        let source = ForwardMessage.Source(key: key, item: bar.id, role: role, author: author, chat: s?.displayTitle(preferTab: preferTab) ?? "",
                                           project: project, machine: s?.assistant == true ? nil : model.machine(key.machineRef)?.name,
                                           time: bar.date ?? item?.ts)
        // The transcript's text, as the bubble or the source card reads it; what the bar has when the item is not loaded.
        let relayed = item.flatMap { MessageSource.of($0) } != nil
        let baseRaw: String
        if let item {
            if item.kind == .visualization {
                baseRaw = item.pageLabel
            } else {
                baseRaw = relayed ? MessageSource.body(item) : (item.text ?? bar.text)
            }
        } else {
            baseRaw = bar.text
        }
        let raw = ReplyPage.withPageNames(baseRaw, reply: item, in: items)
        var full: (() async throws -> String)?
        if let item, item.fullSize != nil {
            full = { [model] in
                guard let api = model.api(key.group) else { throw CancellationError() }
                var whole = item
                whole.text = try await api.fullItem(key, id: item.id).text ?? ""
                whole.fullSize = nil
                whole.injected = nil
                let fullRaw = relayed ? MessageSource.body(whole) : (whole.text ?? "")
                return ReplyPage.withPageNames(fullRaw, reply: whole, in: model.chat(key).items)
            }
        }
        // A picked user row supplies transcript text to the single-message share card.
        let shareText = role == .user || role == .other ? ForwardMessage.body(bar.text, limit: .max) : bar.text
        let sharedText = ReplyPage.withPageNames(shareText, reply: item, in: items)
        let share = menu.shareMessage(text: shareText, isUser: bar.isUser, date: bar.date,
                                      sharedText: sharedText == shareText ? nil : sharedText)
        // A forwarded photo is decoded off the main actor and no larger than a picked one, as the composer will send it
        // (`MessagePhotos.payload`; docs/apple/performance.md, P8).
        let side = MessagePhotos.maxSide
        let images = bar.isUser ? UserBubble.imagePaths(ContextRef.parse(raw).rest) : []
        return ForwardDraft(source: source, raw: raw, full: full, images: images,
                            loadImage: { [model, cwd = s?.cwd] path in
                                guard let data = try? await model.api(key.group)?.fileBytes(machine: key.machineID, path: path, cwd: cwd)
                                else { return nil }
                                return await Task.detached(priority: .userInitiated) { LarkMedia.decode(data, maxPixel: side) }.value
                            }, share: share)
    }

    /// Forward To has gone: share the message as an image, start a new Agent with it, or put it over the target's box.
    func forwardDone() {
        guard let picked = forwardPicked else { return }
        forwardPicked = nil
        switch picked {
        case .share(let m): menu.sharing = m
        case .select(let id):
            #if os(iOS)
            Keyboard.dismiss()
            withAnimation(Theme.Motion.standard) { pick.start(id) }
            #else
            _ = id
            #endif
        case .newAgent(let refs, let images): forwardNewAgent = ForwardNewAgent(refs: refs, images: images)
        case .target(let refs, let images, let target): model.forward(refs, images: images, to: target, group: key.group)
        }
        #if os(iOS)
        // Forwarded: selecting is over. Forward To cancelled (nothing picked) comes back to the selection as it was.
        if case .select = picked {} else if pick.on { pick.end() }
        #endif
    }

    #if os(iOS)
    /// The message a line stands for while selecting (#3838); nil for lines that are not messages. A long answer's parts
    /// (#4970) and companion HTML pages (`pageOwnerID`, #41874) each stand for the one answer they belong to.
    static func pickBar(_ line: ChatLine) -> MessageBarInfo? {
        switch line.content {
        case .row(.page(let item)):
            if let ownerID = line.pageOwnerID {
                return MessageBarInfo(id: ownerID, text: item.pageLabel, isUser: false, date: item.ts, pending: false, starItem: item)
            }
            return ChatRow.page(item).pickBar
        case .row(let r): return r.pickBar
        case .answerPart(let item, _, _, _):
            return MessageBarInfo(id: item.id, text: item.text ?? "", isUser: false, date: item.ts, pending: false, starItem: item)
        default: return nil
        }
    }

    /// Whether a line shows its message's mark: all but an answer's later parts and companion HTML pages, which pick with it.
    static func pickMark(_ line: ChatLine) -> Bool {
        if case .answerPart(_, _, let index, _) = line.content { return index == 0 }
        if case .row(.page) = line.content, line.pageOwnerID != nil { return false }
        return true
    }

    /// Resolves a pressed message id to the id Select Messages picks: a companion HTML page selects its owning reply.
    static func pickTargetID(for id: String, in lines: [ChatLine]) -> String? {
        for line in lines {
            guard let bar = pickBar(line) else { continue }
            if bar.id == id { return bar.id }
            if case .row(.page(let item)) = line.content, item.id == id { return bar.id }
        }
        return nil
    }

    /// The footer, or while selecting the bar with Cancel, the count, Include Questions and Forward · Copy · Export Image in
    /// its place. The composer's words, quotes and pictures are the model's, so it comes back as it was.
    @ViewBuilder var pickOrFooter: some View {
        if pick.on {
            pickBar()
        } else {
            buildFooter()
        }
    }

    /// The bar's closures in a frame of their own (#36129): `pickOrFooter` sits on the session page's deepest path.
    @inline(never) func pickBar() -> AnyView {
        PickBar(pick: pick, cancel: { withAnimation(Theme.Motion.standard) { pick.end() } }, forward: forwardPicks,
                copy: copyPicks, export: exportPicks, refused: pickRefused)
            .stackSegment()
    }

    func pickRefused() {
        Haptics.error()
        model.toast = Toast(String(localized: "Up to \(ForwardMessage.most) messages at a time"), style: .error)
    }

    /// The picked messages as forwards, in the chat's order; with `questions`, with the questions they bring (#9468).
    func pickedDrafts(questions: Bool) -> [ForwardDraft] {
        let ids = questions ? pick.ids.union(PickQuestions.brought(pick.ids, questions: pick.questions)) : pick.ids
        let shown = Dictionary(
            currentLines().compactMap { Self.pickBar($0) }.map { ($0.id, $0) },
            uniquingKeysWith: { a, b in a.starItem?.kind == .visualization && b.starItem?.kind != .visualization ? b : a }
        )
        return model.chat(key).items.compactMap { ids.contains($0.id) ? shown[$0.id] : nil }
            .map { Self.forwardDraft($0, key: key, model: model, menu: menu) }
    }

    /// Forward: the picked messages (and their questions, with Include Questions) to Forward To. Selecting ends once a
    /// target is picked (`forwardDone`); Cancel there comes back to the selection.
    func forwardPicks() {
        let drafts = pickedDrafts(questions: pick.include)
        guard !drafts.isEmpty else { return }
        menu.forwarding = ForwardDraft(pieces: drafts.flatMap(\.pieces), loadImage: drafts[0].loadImage,
                                       // A picked row has only the start of a message the page cut: no card of that.
                                       share: drafts.count == 1 && drafts[0].pieces.allSatisfy { $0.full == nil } ? drafts[0].share : nil)
    }

    /// Copy (#9468): the picked messages (and their questions) as text, each its whole, who wrote it over it; then
    /// selecting ends.
    func copyPicks() {
        let pieces = pickedDrafts(questions: pick.include).flatMap(\.pieces)
        guard !pieces.isEmpty else { return }
        Task {
            do {
                let messages = try await ChatExportRenderer.messages(pieces)
                ExportText.copyToClipboard(messages)
                Haptics.success()
                model.toast = Toast(String(localized: "Copied [Selected Messages]"), style: .success)
                withAnimation(Theme.Motion.standard) { pick.end() }
            } catch {
                Haptics.error()
                model.toast = Toast(error.isOffline ? String(localized: "Can't reach the hub") : error.shown ?? error.localizedDescription,
                                  style: .error)
            }
        }
    }

    /// Export Image (#9468): the preview of the picked messages as a picture; selecting stays, to export again or forward.
    func exportPicks() {
        let without = pickedDrafts(questions: false), with = pickedDrafts(questions: true)
        guard let first = with.first else { return }
        let s = model.session(key)
        exporting = ExportRequest(title: s?.displayTitle(preferTab: s.map { model.prefersHerdrTabName(for: $0) } ?? false) ?? "",
                                  agent: s?.assistant == true ? model.assistantShownName(in: key) : (s?.agentLabel ?? ""),
                                  pieces: { questions in (questions ? with : without).flatMap(\.pieces) },
                                  loadImage: first.loadImage, width: menu.areaWidth > 0 ? menu.areaWidth : Self.phoneWidth,
                                  prefersLetterMark: AgentKind.prefersLetterMark(for: s))
    }

    /// A phone's width, for a picture drawn before the chat knows its own.
    static let phoneWidth: CGFloat = 393
    #else
    var pickOrFooter: some View { buildFooter() }
    #endif

    func closedAgent(_ closed: SessionKey, order: [SessionKey]) {
        guard closed == key else { return }
        // Hosted, it was this one agent's page: it goes, rather than turning into a tab mate's.
        if host != nil { pane = .chat; return back() }
        if let next = AgentCloseRules.next(after: closed, in: order, available: model.siblings(of: key).map(\.key)) {
            switchTo(next)
        } else {
            pane = .chat
            back()
        }
    }

    func switchTo(_ next: SessionKey) {
        guard next != key else { return }
        Haptics.tap()
        rememberReadPosition()
        invalidateScrollWork()
        if scratch.presentationActive { scratch.reading.beginVisit() }
        if viewing != nil { model.unsubscribe(shownKey, by: owner); viewing = nil }
        model.unsubscribe(key, by: owner)
        actions.pendingReviewFallback = nil
        editBranches.resetForSessionSwitch()
        key = next
        entry = nil // a saved place not reached in the last chat is not looked for in this one
        scratch.entryPages = 0
        scratch.olderPaging.reset()
        _ = takeMessageJump() // switched to by a hub link to one of its messages
        userScrolled = false
        settled = false
        setFollow { $0.follow() }
        settleAtEnd()
        bindMenu()
        menu.selected = nil
        if pane == .git || pane == .files { pane = .chat } // the next agent may live in another directory
        AgentMenuRouting.shared.store.clear(.init(session: key, cwd: session?.cwd ?? ""))
        position = ScrollPosition(edge: .top)
        model.subscribe(next, by: owner)
        model.show(next, by: owner)
        model.sawChat(next)
        if style == .dev {
            model.rememberAgentVisit(next)
            #if os(iOS)
            model.chatSwitched[opened] = next == opened ? nil : next
            #endif
        }
    }

    var preferHerdrTabName: Bool {
        guard style == .dev else { return false }
        return session.map { model.prefersHerdrTabName(for: $0) } ?? model.prefersHerdrTabName(for: key.group)
    }

    var title: String {
        if backgroundActivity { return String(localized: "Background activity") }
        if style == .dev, let t = host?.title, !t.isEmpty { return t }
        if style == .dev, let s = session, let tab = s.displayTabName(preferTab: preferHerdrTabName) { return tab }
        let t = session?.title ?? ""
        if style == .assistant { return t.isEmpty || t == "Claude Code" ? "Persona" : t }
        return t.isEmpty ? String(localized: "Chat") : t
    }

    #if os(iOS)
    var starredChatContext: StarredChatContext? {
        guard !ProcessInfo.processInfo.isiOSAppOnMac, shownKey.group == model.hub?.group,
              model.hubFeatures.contains(APIClient.starredMessagesFeature) else { return nil }
        return StarredChatContext(key: shownKey, conversation: style == .assistant ? .assistant : .agent,
                                  title: title, speaker: style == .assistant ? model.assistantShownName(in: shownKey) : (session?.agentLabel ?? ""),
                                  manager: session?.manager, api: model.api(shownKey.group))
    }
    #endif

    var subtitle: String {
        guard let s = session else { return "" }
        if style == .assistant {
            if !model.interactions(for: key).isEmpty { return String(localized: "Waiting for you [Chat View 99e510]") }
            let launcher = model.assistantLaunchers[key] ?? s.launcher
            return s.status.isActive ? String(localized: "Working…") : ([launcher, Fmt.model(s.model)].compactMap { $0 }.joined(separator: " · "))
        }
        let preferTab = preferHerdrTabName
        let primaryTab = s.displayTabName(preferTab: preferTab)
        let titleDetail = s.displayTitleDetail(preferTab: preferTab)
        let machine = model.namedMachine(s.machineRef)?.title ?? s.machineID
        let place = [s.spaceName, primaryTab != nil ? nil : s.slotLabel].compactMap { $0 }.joined(separator: " › ")
        return [titleDetail, s.sourceSubtitle, machine, place.isEmpty ? nil : place, s.hasSource ? nil : s.agentLabel, s.stateLabel(muted: model.isMuted(s))].compactMap { $0 }.joined(separator: " · ")
    }

    /// The extension that opened this Persona conversation (#3758), when `item` is the message it opened it with: the
    /// conversation's first user message, once the page has loaded back to its start (with more to load, the first one
    /// here is not the first). nil for every other message and conversation. With it, which extension that was, whose
    /// own icon the line draws when it can (#10358).
    func externalOpening(_ item: Item) -> (source: AutoConversationSource, opener: ConversationOpener?)? {
        guard style == .assistant, let source = AutoConversationSource.external(session?.origin), !store.hasMore,
              store.items.first(where: { $0.role == "user" && $0.kind == .text })?.id == item.id else { return nil }
        return (source, session.flatMap(ConversationOpener.of))
    }


}


/// A page's dismiss action for code that runs later (a back button's handler). SwiftUI hands out a new `DismissAction`
/// whenever the presentation around the view changes; a big view that declares `@Environment(\.dismiss)` is drawn again
/// each time. `DismissReader` declares it instead and keeps the latest here, unobserved (docs/apple/performance.md P5).
@MainActor final class DismissHolder {
    var action: DismissAction?
}

/// The page owns its row actions until unmount, including while a pushed detail still uses them.
struct DismissReader: UIViewRepresentable {
    let holder: DismissHolder
    let release: () -> Void
    @Environment(\.dismiss) private var dismiss

    func makeCoordinator() -> () -> Void { release }

    func makeUIView(context: Context) -> UIView {
        let view = UIView()
        view.isUserInteractionEnabled = false
        return view
    }

    func updateUIView(_ view: UIView, context: Context) { holder.action = dismiss }
    static func dismantleUIView(_ view: UIView, coordinator: () -> Void) { coordinator() }
}

/// Isolated background driver that syncs `session?.checklist` into `ChatStore.latestPlan` only for older-node
/// `.session` plan sources, so `ChatView.body` never re-maps checklist items during streaming/scroll redraws (#48751).
struct ChatSessionPlanDriver: View {
    let model: AppModel
    let key: SessionKey
    let store: ChatStore

    private struct SyncKey: Equatable {
        var storeID: ObjectIdentifier
        var checklist: SessionChecklist?
    }

    var body: some View {
        if case .session = store.latestPlanSource {
            let checklist = model.session(key)?.checklist
            Color.clear
                .frame(width: Theme.Space.flush, height: Theme.Space.flush)
                .onChange(of: SyncKey(storeID: ObjectIdentifier(store), checklist: checklist), initial: true) { _, next in
                    store.syncSessionChecklist(next.checklist)
                }
        }
    }
}

/// Isolated background driver that observes `ChatStore.workflowFoldIndex` and fetches folded workflow calls without
/// making `ChatView.body` scan `store.items` or subscribe to workflow fold updates (P4/P5, #48751).
struct ChatWorkflowFoldsDriver: View {
    let store: ChatStore
    let key: SessionKey
    let runs: [WorkflowRun]
    let model: AppModel

    var body: some View {
        let folds = store.workflowFoldIndex.foldsHoldingCalls(runs: runs)
        Color.clear
            .task(id: folds.map(\.id)) {
                await WorkflowCallCard.fetchFolds(folds) { [model, key] f in
                    try? await model.unfold(key, f)
                    // Came: it gave its place to its work. Still there: it failed, or there was no hub to ask.
                    return !model.chat(key).items.contains { $0.id == f.id }
                }
            }
    }
}

/// Isolated background driver that tracks the replacement Codex live thread via `AppModel.codexThread(replacing:paneID:)`
/// so `ChatView.body` never reads `model.sessionsByMachine` directly (P5, #48751).
struct ChatCodexFollowDriver: View {
    let key: SessionKey
    let awaitingPane: String?
    let model: AppModel
    let onFollow: (SessionKey) -> Void

    /// The pane of a Codex opened with no first message (`Session.awaitingFirstMessage`): once its first message goes in,
    /// from here or its terminal, its row goes and the thread's comes in that pane, and the page follows it there.
    @State private var codexWaitingPane: String?
    /// The waiting row the pane was noted for: the page follows only while it still shows that row.
    @State private var codexWaitingID: String?

    private var codexThread: SessionKey? {
        guard let pane = codexWaitingPane, codexWaitingID == key.sessionID else { return nil }
        return model.codexThread(replacing: key, paneID: pane)
    }

    var body: some View {
        Color.clear
            .onChange(of: awaitingPane, initial: true) { _, pane in
                if let pane { codexWaitingPane = pane; codexWaitingID = key.sessionID }
            }
            .onChange(of: codexThread) { _, next in
                guard let next else { return }
                codexWaitingPane = nil
                onFollow(next)
            }
    }
}

/// Per-chat bookkeeping that must not redraw the page when it changes. A plain class held in @State: SwiftUI keeps
/// the same instance across renders but does not observe it.
final class ChatScratch {
    nonisolated struct WarmKey: Hashable, Sendable {
        let session: SessionKey
        let resets: Int
        let revision: Int

        @MainActor init(_ store: ChatStore) {
            session = store.key
            resets = store.resets
            revision = store.rebuildRevision
        }
    }

    private var warmed: WarmKey?

    func itemsToPrewarm(in store: ChatStore) -> [Item] {
        guard let warmed, warmed.session == store.key, warmed.resets == store.resets else {
            return store.itemsToPrewarm(after: -1)
        }
        return store.itemsToPrewarm(after: warmed.revision)
    }

    func finishPrewarm(_ pass: WarmKey, in store: ChatStore) {
        if pass == WarmKey(store) { warmed = pass }
    }

    struct Transcript: Equatable {
        let session: SessionKey
        let revision: Int
        let frozenCut: Int?

        init(_ store: ChatStore, frozenCut: Int?) {
            session = store.key
            revision = frozenCut == nil ? store.version : store.prefixRevision
            self.frozenCut = frozenCut
        }
    }

    var revealingReply: (id: String, until: Date)?
    var liveReplyBefore: String?
    struct LinesKey: Equatable {
        var transcript: Transcript
        var first: String?
        var live: String?
        var open: Set<String>
        var runs: Set<String>
        var frozen: ChatView.Frozen?
        /// The assistant conversation's feed items (TasksStore): one more is a new line.
        var feed: ChatLines.FeedKey = .cards([])
        /// Earliest loaded transcript timestamp while `hasMore` is true (clips historical feed cards).
        var feedEarliest: Date? = nil
        /// Withholds unanchored historical feed cards during cold load or unanchored reloads.
        var holdUnanchoredFeed = false
        /// U7 causal fields of the feed cards (anchor, turn, sequence, epoch and time).
        var feedCausal: [String] = []
        /// Inclusive U7 clear floor from the wire `clear_floor_seq + 1` (0 before clear or when absent).
        var feedClearFloor: Int64? = nil
        /// U7 settled fallback/error reveal flags, older-history continuation and before-clear view state.
        var feedSettled = false
        var feedError = false
        var feedHasMore = false
        var feedBeforeClear = false
        /// Live U7 timeline version (rewind/deferred/settled-fallback state changes rebuild the lines).
        var feedU7Version: Int = 0
        /// The running turn's next words are streaming (`ChatLines.lines`).
        var streaming = false
        var minimalReplies = false
        /// Subagent status affects the running summary even when all cards are folded.
        var quietAgents: Set<String> = []
        /// Listed Workflow calls keep their own cards outside chip runs, inside the work summary.
        var workflowCalls: Set<String> = []
        /// Today, in an assistant conversation: on a new day yesterday's task cards are lines and give back the hand-offs
        /// they took in (`SentToAgents.takenIn`, #1668).
        var day: Date?
        var supervision: Set<String> = []
        var active = false
        /// Background rounds fold (`ChatLines.foldBackground`): the main conversation with the hub's switch on.
        var background = false
        var compactBackgroundSources = false
        var foldRoutineRelayReplies = false
        var latestReplyNeedsAttention = false
        var detachBackground = false
        /// The header shows the session's closeout card: its raw block is left out of the last reply.
        var closeout = false
        /// Folded children placed in this chat. A change of row rebuilds the lines.
        var children = ""
        /// The permission mode changes merged in (#10297): one more is a new line.
        var modes: [String] = []
        /// Whether completed Agent exchanges emit Changed Files cards (#12016), and the folder used for display paths.
        var turnChanges = false
        var cwd = ""
        var processLayout: MessageProcessLayout?
        var botmuxMode: BotmuxDisplayMode = .decoded
        var botmuxSession = false
        var branchStamp = ""
        var collaborationRoles = false
        var engineHistoryKey = ""
        var engineHistoryVersion = 0
        var askedModel: String? = nil
        var replyModelAgent: String? = nil
        var activeModelFallback: ModelRefusal? = nil
        var reportedModels: [String: String]? = nil
        var backgroundFolds: String = ""
        var activePending = BackgroundFoldPending.none
        var timelinePolicyFingerprint: String = ""
        var timelineEntriesVersion: Int = 0
        var feedTimelineEntriesVersion: Int = 0
    }
    #if canImport(PersonaAgentSwitch)
    /// Next oldest `engine_history` window to load on scroll-up (`EngineTimeline.next`), kept unobserved in scratch.
    var nextEngineWindow: HistoryWindow? = nil
    #endif
    /// What was sent from this chat lately: its transcript copy arriving brings you to the newest, others do not.
    var sentHere: [(id: UUID, text: String)] = []
    /// When the last message went out from here, and when the user last took the list (a drag): a message's
    /// transcript copy only brings you to the newest if you have not scrolled since sending it.
    var sentAt = Date.distantPast
    var lastUserScroll = Date.distantPast
    /// The frozen chat's rows up to its last exchange (`ChatStore.rebuild`).
    private var frozenSettled: (session: SessionKey, revision: Int, rows: ChatStore.SettledRows?)?

    func frozenBlocks(in store: ChatStore, cut: Int) -> [ChatBlock] {
        let reusable = frozenSettled?.session == store.key && frozenSettled?.revision == store.prefixRevision
        let built = ChatStore.rebuild(Array(store.items.prefix(cut)), settled: reusable ? frozenSettled?.rows : nil)
        frozenSettled = (store.key, store.prefixRevision, built.settled)
        return built.blocks
    }

    var planRowIDs: [String: String] = [:]
    /// Rows on screen (for remembering where you left off), written by the list as it scrolls.
    var visibleLines: [String] = [] { didSet { reading.updateVisible(readingLines) } }
    var reading = ChatReadingCheckpoint()
    var processParents: [String: String] = [:]
    var readingLines: [String] {
        processParents.isEmpty ? visibleLines : visibleLines.map { processParents[$0] ?? $0 }
    }
    var presentationActive = false
    /// Rows with any part on screen (`ChatView.mendBlankLanding`).
    var drawnLines: [String] = []
    #if os(iOS)
    let questionReadDisplay = ChatQuestionReadDisplay()
    private(set) var questionReadList: (key: SessionKey, build: Int, layout: ChatQuestionReadLayout)?

    func questionReadLayout(for key: SessionKey, build: Int) -> ChatQuestionReadLayout {
        if let list = questionReadList, list.key == key, list.build == build { return list.layout }
        let layout = ChatQuestionReadLayout { [weak self] in self?.observeQuestionReads($0) }
        questionReadList = (key, build, layout)
        return layout
    }

    func observeQuestionReads(_ layout: ChatQuestionReadLayout) {
        guard let list = questionReadList, list.layout === layout,
              let (hub, opening) = questionReadDisplay.opening(for: list.key) else { return }
        layout.observe(drawnLines, hub: hub, in: opening) { [weak self, weak layout] in
            guard let self, let layout, questionReadList?.layout === layout else { return nil }
            return (drawnLines, listFrame)
        }
    }
    #endif
    /// When a work line was last folded (the list may follow again if that leaves it at the newest end).
    var foldedAt = Date.distantPast
    /// That fold was of a line held anchored (`ChatFollow.hold(anchored:)`: opened at the newest end), and the list
    /// goes back to the newest end from it; not one folded where the user reads.
    var foldedAnchored = false
    /// Where the lazy stack last placed its first row, the end sentinel, from the stack's top (0 when laid out right;
    /// `ChatView.mendMisplacedStart`), and when the list was last built again for it.
    var startY: CGFloat = 0
    /// Content-space span of the newest transcript line (`ChatLayout.rowSpacing` past the sentinel or preceding pending row).
    var newestLineSpan: ChatRowSpan?
    /// Content-space span of the pending/undelivered row immediately preceding the newest transcript line, if any.
    var beforeNewestSpan: ChatRowSpan?
    /// Latest flattened row order built for `chatRows` (newest first), used by missing-row hole detection (#22618).
    var stackRows: [ChatStackRow] = []
    /// ID of the pending/undelivered row directly before `lines.last`, if any.
    var beforeNewestID: String?
    var startMendedAt = Date.distantPast
    var mendBudget = ListMendBudget()
    var startMendTask: Task<Void, Never>?
    var missingRowTask: Task<Void, Never>?
    #if DEBUG
    var startMends = 0 // lists built again for a misplaced newest end (#7382), for the scroll probe
    var missingRowMends = 0 // lists built again for a missing visible row hole (#22618), for the scroll probe
    var inactiveTransitions = 0
    var latestCheckpoints = 0
    var savedCheckpoints = 0
    var checkpointProjections = 0
    var checkpointLine: String?
    var restoredLine: String?
    #endif
    #if DEBUG
    /// Landings that left nothing drawn (`ChatView.mendBlankLanding`, `probe.chat-rows`).
    var blankLandings = 0
    /// Where the list is and how tall its content is (`probe.chat-rows`).
    var scrollY: CGFloat = 0
    var contentHeight: CGFloat = 0
    /// The scroll phase's last change, from and to (`ScrollTrace`).
    var phase = ""
    #endif
    /// Tracks drag/glide phases across a touch cycle so catching a decelerating glide with a tap settles via `released()`.
    var scrollGesture = ChatScrollGesture()
    /// The finger is on the list (or it is gliding after a flick): only then does the chrome follow it.
    var userDragging: Bool {
        get { scrollGesture.userDragging }
        set { scrollGesture.setUserDragging(newValue) }
    }
    /// The list sits exactly at its newest end (offset at the content inset).
    var atNewest = false
    /// How far the list is from its newest end (pt; the flipped list's offset past its inset).
    var newestGap: CGFloat = 0
    /// Headers opened or folded (`ChatView.holdFollow`): only the last one's hold ends the follow state's.
    var holds = 0
    /// The saved place's search for older pages (`ChatView.searchOlderForEntry`).
    var entryPages = 0
    var entrySearching = false
    /// Per-gesture automatic older-page fill budget (`ChatOlderPagingBudget`).
    var olderPaging = ChatOlderPagingBudget()
    /// Last time the user scrolled or touched the header: the chrome folds itself after a few idle seconds.
    var lastActivity = Date.now
    var linesKey: LinesKey?
    var lines: [ChatLine] = []
    /// Card reply adjacency and jump targets computed once per `lines` rebuild (`CardReplyPlacement`, #24998).
    var cardReplyPlaces: [String: CardReplyPlace] = [:]
    /// Stable coalescing loader for `GET /items?user_inputs=1&meta_only=1` (lazily created on first use; P3).
    var userInputIndexLoader: ChatUserInputIndexLoader?
    @MainActor func inputIndexLoader() -> ChatUserInputIndexLoader {
        if let existing = userInputIndexLoader { return existing }
        let created = ChatUserInputIndexLoader()
        userInputIndexLoader = created
        return created
    }
    /// Folded children of the open parent, read once while the lines are built and handed to the cards.
    var childRows: [Session] = []
    /// Where each open work line's header is on screen (global midY), and the list's frame: folding or opening from
    /// the header keeps the header under the finger.
    var workHeadY: [String: CGFloat] = [:]
    var listFrame: CGRect = .zero
    /// Where the list itself ends on the window (`listFrame` is the part of it over the footer).
    var listEdge: CGFloat = 0
    /// Where the line being landed on is on screen, its top and bottom (`ChatView.landing`).
    var landingSpan: ClosedRange<CGFloat>? {
        didSet {
            // Under a resting finger too: a name put in just before it came down is not laid out yet; none is after.
            guard let (edge, at, pin) = landingKeeps, let list = pin.list, !list.isDragging, !list.isDecelerating,
                  let now = landingSpan?[keyPath: edge], abs(at - now) >= 0.5 else { return }
            // Flipped: toward older lowers it. Never past an end of the list.
            let target = min(max(list.contentOffset.y + at - now, ChatJumpRun.newest(list)), ChatJumpRun.oldest(list))
            if abs(target - list.contentOffset.y) >= 0.5 { list.contentOffset.y = target }
        }
    }
    /// Where the line landed under stays while the files of the first screen are answered, and the pin of the list moved for it.
    var landingKeeps: (edge: KeyPath<ClosedRange<CGFloat>, CGFloat>, at: CGFloat, pin: ChatPin)?
    /// The list's horizontal offset at rest (-16: the side margins are content margins). Vertical jumps keep it:
    /// `scrollTo(y:)` set it to 0 and the page lost its margins.
    var offsetX: CGFloat = 0
    #if DEBUG
    var endJumps = 0 // jumps to the newest (scrollToEnd), for the scroll probe
    var glideTaps = 0 // ↓ tapped while the list glided (#3027), for the scroll probe
    var jumpMs = -1 // how long the last ↓ took to the newest end (#3027), for the scroll probe
    var jumpSlips = 0 // ↓ landed and the list was taken away from the newest end while following (#4788), for the scroll probe
    var lineY: [String: CGFloat] = [:] // each line's top on screen, for the fold probe (-showFoldProbe)
    #endif
}

extension View {
    /// DEBUG, with -showFoldProbe or -probes: records the line's top in `MessageMenu.area` (fold probe, `probe.chat-rows`).
    /// Otherwise nothing.
    @ViewBuilder func debugLineY(_ id: String, _ scratch: ChatScratch) -> some View {
        #if DEBUG
        if ChatView.foldProbe || ScreenProbe.enabled {
            onGeometryChange(for: CGFloat.self, of: { $0.frame(in: .named(MessageMenu.area)).minY.rounded() }) { scratch.lineY[id] = $0 }
        } else {
            self
        }
        #else
        self
        #endif
    }
}

extension View {
    /// Reports where this line is in `MessageMenu.area` while the chat lands on it (`ChatView.landEntry`). On every line, to say nothing on
    /// the others: put on and taken off, it would make the line anew.
    func landingFrame(_ on: Bool, _ scratch: ChatScratch) -> some View {
        onGeometryChange(for: ClosedRange<CGFloat>?.self, of: { geometry in
            guard on else { return nil }
            let frame = geometry.frame(in: .named(MessageMenu.area))
            return frame.minY.rounded()...frame.maxY.rounded()
        }) { if let span = $0 { scratch.landingSpan = span } }
    }
}


#if DEBUG
/// The open conversation (`probe.chat`, docs/apple/ios-state.md): which one, for the tests to check against what was tapped.
nonisolated struct ChatShown: Encodable, Equatable {
    var key: String
    /// How many times this conversation has appeared since launch (`ChatView.appearances`).
    var appeared: Int
    /// The exact line the most recent link or quote highlighted.
    var highlighted: String? = nil
}

/// `probe.chat-rows`: the items and lines the chat has, how many lines are on screen, the top one and where it is.
nonisolated struct ChatRowsShown: Encodable, Equatable {
    var items: Int
    var lines: Int
    var visible: Int
    /// Rows with any part on screen (`visible` counts a row once half of it is).
    var drawn: Int
    var top: String?
    var topY: Int?
    var newest: Bool
    var follows: Bool
    var offset: Int
    var content: Int
    var frozen: Bool
    /// The newest few lines' ids (their ends).
    var ids: [String]
    /// The list's horizontal offset (-16 at rest: the side margins).
    var x: Int
    /// Within `ChatFollow.tolerance` of the newest end; the follow mode; ↓ Jump to Latest shows; how far the list is from its
    /// newest end (pt); a finger is on it; the pin holds a header.
    var near: Bool
    var mode: String
    var arrow: Bool
    var gap: Int
    var dragging: Bool
    var held: Bool
    /// Landings that left nothing drawn and were mended (`ChatView.mendBlankLanding`).
    var blank: Int
    /// ↓ taps that came while the list still glided after a flick (#3027), and how long the last ↓ took to the newest
    /// end (ms; -1: none yet).
    var glideTaps: Int
    var jumpMs: Int
    /// ↓ landed and the list was then taken away from the newest end while following (#4788): it went there again.
    var slips: Int
    /// The list's distance from its newest end as its scroll view has it now (pt; -1: not known), not SwiftUI's
    /// geometry, which can lag a move made on the scroll view (#1211).
    var listGap: Int
    /// The newest line has some part on screen.
    var lastShown: Bool
    /// SwiftUI's stored scroll position names a row: once a row was opened (`ChatPin.letGo`), the user's own scrolling
    /// stores the row it leaves on screen, and SwiftUI scrolls back to it when the content changes (#4788).
    var storedRow: Bool
    /// Where the newest line starts in the list's content (16, the rows' spacing past the end sentinel, when the lazy stack
    /// placed it from its start; #7382).
    var newestY: Int?
    /// Lists built again because the stack had placed its newest end elsewhere (`ChatView.mendMisplacedStart`).
    var startMends: Int
    /// Lists built again because an expected visible row went missing from `drawnLines` (`ChatView.mendMissingRow`).
    var missingRowMends: Int
}
#endif

