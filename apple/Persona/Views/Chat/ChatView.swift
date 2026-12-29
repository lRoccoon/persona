import BeautifulUI
import MarkdownUI
import OSLog
import PersonaKit
import PersonaModuleAPI
import PhotosUI
import SwiftUI
#if os(iOS)
import UIKit
#endif
#if DEBUG
import notify
#endif
import PersonaWire
#if canImport(PersonaAgentSwitch)
import PersonaAgentSwitch
#endif

enum ChatStyle {
    /// Develop: every step visible, tab bar hidden.
    case dev
    /// Chat (assistant): thoughts hidden, tool runs folded into one line, lives at the root of its tab.
    case assistant

    func allowsSwipeQuotes(inHorizontalPager: Bool) -> Bool {
        self == .dev || !inHorizontalPager
    }
}

nonisolated enum AssistantReplyPresentation {
    static let preferenceKey = "assistant.minimalReplies"
    static let enabledByDefault = false
}

struct ChatView: View {
    @Environment(AppModel.self) var model
    #if DEBUG
    @Environment(\.streamScrollFixture) var streamScrollFixture
    #endif
    @Environment(\.scenePhase) var scenePhase
    @Environment(\.dynamicTypeSize) var typeSize
    @Environment(\.inHorizontalShellPager) var inHorizontalShellPager
    /// The session on screen; the sibling strip can switch it to another agent in the same space.
    @State var key: SessionKey
    var style: ChatStyle = .dev
    @StoredValue(BotmuxDisplayMode.storageKey) var botmuxMode: BotmuxDisplayMode = .decoded
    #if os(iOS)
    @Environment(\.horizontalSizeClass) var horizontalSizeClass
    @Environment(\.leadingIconRailShown) var leadingRail
    @StoredValue(AssistantReplyPresentation.preferenceKey) var prefersMinimalReplies = AssistantReplyPresentation.enabledByDefault
    #endif

    var isBotmuxSession: Bool { session?.host == "botmux" || session?.hostKind == "botmux" }
    @State var position = ScrollPosition(edge: .top) // .top is the newest end of the flipped list
    /// Where the chat stands with its newest end: ↓, following and holding back all come from it (#1046). Changed
    /// through `setFollow` only.
    @State var follow = ChatFollow()
    /// Hide the arrow for the first moment on entry (it would flash while the list settles at the end).
    @State var settled = false
    /// Bumped when a message's wait for the hub to say working runs out (`ChatAwaitingTurn.window`): drawn again then.
    @State var awaitTick = 0
    /// The pin is bringing a header up to show what opened under it (`ChatPin.onRising`): no ↓ for that moment.
    @State var pinRising = false
    @State var showTerminal = false
    /// The terminal a card's View Terminal brought up (this chat's or another session's card over the composer): held here,
    /// so a card that is withdrawn or made again under it does not take it away (#38698).
    @State var cardTerminal = CardTerminalPresenter()
    /// The terminal comes up to resume a stopped Agent at once (Resume in Terminal, #5521): it shows the resume's progress
    /// and connects as soon as the Agent is up.
    @State var resumeOnOpen = false
    @State var file: FileRef?
    /// A knowledge note's block from Add as Context (#3721), opened from the bubble.
    @State var openedKnowledge: KBEntry?
    /// Unified Session Overview sheet (iPhone) / inspector (iPad) and full Subagent Detail navigation (#27, #14322).
    /// Held as one reference so `ChatView` stays small on the stack (`MainPagesStackTests`).
    @State var overviewUI = SessionOverviewUI()
    #if os(iOS)
    /// Single reference holder for Duo Wave 2 extras (In-Chat Find, Context Inspector), keeping `ChatView` small.
    @State var duoExtras = ChatDuoExtrasUI()
    @StoredValue(CompactFloatingChromePrefs.enabledKey) var compactFloatingChrome = CompactFloatingChromePrefs.enabledByDefault
    @State var floatingChrome = CompactFloatingController()
    /// Opt-in wide reading measure on unfolded Duo / iPad (760 pt standard vs 1024 pt wide, aligned with Web ChatWidthToggle).
    @StoredValue("chat.wideWidth") var wideWidth = false
    #endif
    /// Opens a folded child's full detail from an inline `ChildSessionCard` (P5, reference object).
    @State var childOpener = ChildSessionOpener()
    /// Its side sessions' sheet and the side shown over it (#7944, `SideSessionsPresentation`): one reference, so the
    /// page's value stays as small as it was (`MainPagesStackTests`).
    @State var sideUI: SideSessionsUI
    #if os(iOS)
    /// The review page of this session's changes (#151).
    @State var reviewRequest: ReviewRequest?
    #endif
    /// A hosted header's goal mark opened (`GoalSheet`); the open header's `GoalBar` keeps its own.
    @State var showGoal = false
    /// A permission-mode pick waiting for its confirmation (`SessionModes.confirmation`, #3719).
    @State var modeConfirm: ModeConfirm?
    /// A mode change on its way to the node: the header's mode draws a spinner in place of its symbol.
    @State var modeChanging = false
    @State var debugImages: [ImagePayload]?
    @State var showTodoDetail = false
    /// A to-do, knowledge entry or computer opened by a hub link in this chat (#2696, #9926).
    @State var hubSheet: HubLinkSheet?
    @State var showLink = false
    @State var pane: SessionPane = .chat
    /// A file the Files pane shows in its folder (the preview's Show in Files Page, #5827).
    @State var filesReveal: String?
    /// Kept when the Files pane swaps back to Chat, so an unfinished remote operation can be seen again.
    @State var folderTransfers = FolderTransfers()
    var git: GitStatus? {
        session.flatMap { AgentMenuRouting.shared.gitStatus($0) }
    }
    @State var menu = MessageMenu()
    /// What Forward To picked (#3807): done once its sheet has gone, as a navigation made while it goes is dropped.
    @State var forwardPicked: ForwardOutcome?
    /// A forward on its way to a new Agent: New Chat with it over the first message.
    @State var forwardNewAgent: ForwardNewAgent?
    #if os(iOS)
    /// Select Messages (#3838): the messages picked to forward together, while selecting.
    @State var pick = MessagePick()
    /// Export Image (#9468): the picked messages on their way into a picture (`ChatExportSheet`).
    @State var exporting: ExportRequest?
    #endif
    #if os(iOS)
    /// Full Page in this chat's system screenshot (#1609).
    @State var fullPage = ChatFullPage()
    #endif
    /// Work lines the user tapped open (by line id; kept here so lazy rows coming back keep their state).
    @State var openWork: Set<String> = []
    @State var openSupervision: Set<String> = []
    /// Runs of tool calls (`ChatLine.toolRun`) opened into a row per call.
    @State var openRuns: Set<String> = []
    #if canImport(PersonaAgentSwitch)
    /// Lazy multi-leg `engine_history` controller (`EngineTimeline.stitch`, #23393).
    @State var engineHistory = EngineHistoryController()
    #endif
    /// While you read history, the chat is drawn from the items it had when you left the newest end (inserting at the
    /// newest end of the flipped list would push what you read); history loaded at the far end, and holes filled
    /// behind it, still show. Cleared when you are back at the newest. It used to keep the lines up to the newest
    /// line's id, but those ids change as a turn goes on (the answer folds into the work line, a finished turn's work
    /// lines merge), and losing the id let everything in at once.
    @State var frozen: Frozen?
    /// Bumped to build the chat's scroll view again (after a fold that left it drawing nothing).
    @State var listBuild = 0

    struct Frozen: Equatable {
        var seq: Int
        var part: Int
        /// The turn that was running: its lines stay as they were drawn (live work line, answer not yet picked).
        var live: String?
        /// The streamed words and the unsent messages on screen then: they stay as they were. Taken away, they went from
        /// under the finger the moment it drew the list away from a streaming reply, the list jumped by their height,
        /// and came back on release (the Mac, 2026-11-04: 80 pt into a drag the list was at the newest again, 380 pt
        /// away as it glided, then back).
        var text = ""
        var minimalReplyProgress = false
        /// By `ChatLines.frozenKey`, which a resend keeps (its id changes).
        var pending: Set<String> = []
        /// Where the failed ones among them were drawn: the line each sat before (`ChatLines.placeFrozen`).
        var failedAt: [String: String] = [:]
        /// Where failed server-kept undelivered messages were drawn: the line each sat before (`ChatLines.placeFrozenUndelivered`).
        var undeliveredAt: [String: String] = [:]
    }
    /// The user dragged the list at least once: only then does reaching the top load older pages (a lazy stack may
    /// lay out the top row while settling at the bottom, which used to chain-load history on entry).
    @State var userScrolled = false
    @State var entered = false
    #if DEBUG
    /// How many times each conversation has appeared since launch (`probe.chat`'s `appeared`). Opened at launch it
    /// appeared three times within 0.2 s while the shell's navigation went back and forth (2026-11-02): once it is.
    static var appearances: [String: Int] = [:]
    @State var appearCount = 0
    #endif
    /// Where to land on entry, once the lines are there: the start of the latest answer (finished, unread) or where
    /// you left off (finished, read), or the message a hub link named (`?at=`, #2696).
    @State var entry: Entry?
    /// Lines on screen (for remembering where you were).
    /// Bookkeeping written while scrolling (visible rows, finger down) and the cached lines: kept out of SwiftUI's
    /// state so writing it never re-renders the page.
    @State var scratch = ChatScratch()
    /// Keeps a tapped header in place while what it opens settles (`ChatPin`).
    @State var pin = ChatPin()
    /// ↓'s jump to the newest end, run on the list itself (#3027).
    var jumpRun: ChatJumpRun { pin.jumps }
    /// Work lines just opened, until when their steps fade in as they appear (they arrive from the hub after the tap,
    /// `Unfolding`). Closing has no such phase: what closes goes at once (#3005).
    @State var revealUntil: [String: Date] = [:]

    enum Entry: Equatable {
        case latestAnswer, line(String), message(String)
        /// The message a task's card is about (#12625), found once the items are in.
        case card(Interaction)
        #if os(iOS)
        case starred(MessageJump)
        #endif
    }
    #if os(iOS)
    @State var checkedStar: UUID?
    #endif
    /// The line being landed on, measured while landing and while its place is kept (`landingFrame`).
    @State var landing: String?

    /// Captured for this visit, not looked up while the old page goes away after an assistant switch.
    let readingOwner: String?
    var readKey: String {
        let key = ChatReadingCheckpoint.storageKey(shownKey)
        return readingOwner.map { key + ".phone." + $0 } ?? key
    }
    @State var renaming: Session?
    @State var closing: Session?
    @State var deleting: Session?
    @State var deletingAssistant = ConversationDeleteController()
    /// The plan sheet (`PlanSheet`), and whether the newest plan's line is on screen (if not, its pill shows).
    @State var planOpen = Self.debugPlanSheet
    @State var historicalPlan: ChatPlan?
    @State var visiblePlanCallID: String?
    /// The page's dismiss action, read by `DismissReader` and kept unobserved: `@Environment(\.dismiss)` on this view
    /// changed each time the shell's page went behind or came back, and drew the whole chat again (#5438).
    @State var dismissChat = DismissHolder()
    /// Hosted by a page about something else (a task's sheet, `HostedChat`): its header is the page's only one.
    @Environment(\.hostedChat) var host
    /// In the detail column of a split (iPhone Duo open): the list is beside the chat, the tab bar stays.
    @Environment(\.splitDetail) var split
    #if os(iOS)
    @Environment(\.duoExpandedSafeBottom) var duoExpandedSafeBottom
    #endif
    /// A task's detail goes on the stack's path, not pushed by view from here (#13156).
    @Environment(\.taskDetailByValue) var taskDetailByValue
    @Environment(\.splitPush) var splitPush
    @Environment(\.splitShowList) var showList
    /// The Persona conversation in the shell (docs/apple/ios.md「New shell」).
    @Environment(\.shellChat) var shellChat
    @Environment(\.shell) var shell
    /// iPhone Duo's bars down the side: the shell's bar over the Persona conversation is the side rail (`ShellSideRail`).
    @Environment(\.shellRailEdge) var railEdge
    /// Room under the assistant's top bar for what the page draws there (a space conversation's categories, #13500).
    @Environment(\.assistantTopExtra) var topExtra
    /// iPhone Duo's side column under the tab bar: how much of it this chat's buttons have (`sideButtons`, #9837).
    @Environment(\.sideColumn) var sideColumn
    /// The page draws this chat's lifted message (`MessageLiftHost`).
    @Environment(\.messageLiftHost) var liftHost
    #if os(iOS)
    @Environment(\.replySpeechContext) var replySpeechContext
    #endif
    /// The shell's composer (`ShellComposerBar`): the assistant's conversation and, in the shell, an agent's too, in every
    /// style (#1091). Other platforms retain `ComposerRow` / `PromptComposer` and their mode chips. On the Mac
    /// the card in every style but BeautifulUI's (its prompt bar is already one): the field, and under it Add, the model
    /// and its modes, send / stop, as Codex's and ChatGPT's desktop apps (#2113).
    var usesShellComposer: Bool { shellChat || shell != nil || ChatComposerKind.card }
    /// The system presents bars down the side of the screen (iPhone Duo closed, or open in landscape).
    @State var barsVertical = false
    /// The slim header's height while the actions are in the side column (`sideHeader`).
    @State var sideHeaderHeight: CGFloat = 0
    /// The keyboard is up on the composer: the slim header gives its rows to the chat (`sideHeader`).
    @State var composerTyping = false
    /// Safari-style chrome (title row, agent strip, tabs): it follows the finger as the list scrolls and settles
    /// open or folded when the finger lifts. Its own object so the per-frame updates only redraw the header.
    @State var chrome = ChatChrome()
    /// The page's height, read by the pending cards only (#926).
    @State var footerRoom = FooterRoom()
    /// The chat pane's bottom safe area (the home indicator, or the keyboard): a floating composer's list runs on under it.
    @State var paneSafeBottom: CGFloat = 0
    /// Where each pending card's message is in the chat, for its View in Chat (#9392).
    @State var cardSources = CardSources()
    /// The assistant's pager over the composer and its To Decide entry (#12831).
    @State var dock = QuestionDockState()
    /// The composer's @ list is open (`MentionMenuOpen`): the cards over the composer step aside until it closes, as on the
    /// new conversation's page; above the keyboard the cards, the list and the composer do not fit together.
    @State var mentionOpen = false
    @Environment(\.openSpace) var openSpace
    @State var link: LinkTarget?
    /// ⋯ › Preview's list of the session's dev servers, and the one picked there, opened once the list is gone (#150).
    @State var previewing = false
    @State var previewPicked: PreviewOption?
    /// ⋯ › Share: native Agent conversation sharing sheet (#24394).
    @State var sharingAgentSession = false
    /// Where a Model Not Connected card's Fix It goes (`ReadinessSheets`).
    @State var readinessRoute: ReadinessRoute?
    /// A Persona conversation's own model picker, shared by its composer (Main chat) and model-route remedy (#10365).
    @State var showAssistantModel = false
    @State var exhaustedAccount: AgyAccountChoice?
    @State var assistantPanel: AssistantModelPanelModel?
    /// The image viewer, shown by the page rather than the row it was opened from (`viewImages`).
    @State var viewingImages: ImageViewing?
    @Namespace var imageZoom
    /// Tool calls the user opened or closed (`openTools`).
    @State var openTools = OpenTools()
    /// What the environment's actions call (`ChatActions`).
    @State var actions = ChatActions()
    /// The line a quote just led back to, lit up for a moment (`QuoteFlash`).
    @State var quoteFlash: QuoteFlashMark?
    /// The right-edge navigator while a finger is on it (new conversation layout, `ChatEdgeScrub`).
    @State var scrub = EdgeScrubState()
    @State var userInputIndex: (key: SessionKey, index: ChatUserInputIndex)?
    /// The permission mode changes the hub recorded for an Agent's chat (#10297, `loadModeChanges`), by session, and
    /// the chat and mode they were last read for.
    @State var modeChanges: (key: SessionKey, changes: [APIClient.ModeChange])?
    @State var modeChangesRead: String?
    @State var navigationJump: EdgeMark?
    #if os(iOS)
    @State var directionLinkRequest: String?
    @State var directionLink: DirectionMessageLink?
    @State var earlierHistoryRequest = 0
    @State var earlierFeedRequest = 0
    @State var earlierFeedFailed = false
    #endif
    /// Offered once this chat's pending card was answered and another conversation needs you (#4348); nil until then.
    @State var offeredNext: SessionKey?
    /// Explicit `#1808` session review menu availability and submission state (kept as one reference for stack budget).
    @State var sessionReview = SessionReviewMenuModel()

    /// `sidePage`: the page is a side session's or subagent's own (`SideSessionPage`, `SubagentDetailPage`), which shows
    /// that session directly without redirecting to its parent. `initialSubagent`: an embedded `parent@agent` subagent to
    /// show immediately when hosted by `SubagentDetailPage`.
    init(key: SessionKey, style: ChatStyle = .dev, itemManager: String? = nil, sidePage: Bool = false,
         backgroundActivity: Bool = false, initialSubagent: Subagent? = nil, readingOwner: String? = nil) {
        self.readingOwner = readingOwner
        // Built again for the same path (a tree swap): the agent its header switched to, not the one it opened with.
        #if os(iOS)
        var start = style == .dev && !sidePage ? AppModel.shared.chatSwitched[key] ?? key : key
        #else
        var start = key
        #endif
        var landing: SessionKey?
        if style == .dev, !sidePage, let parent = AppModel.shared.sideParent(of: start) {
            landing = start
            start = parent
        }
        _sideUI = State(initialValue: SideSessionsUI(shown: landing))
        _key = State(initialValue: start)
        _viewing = State(initialValue: initialSubagent)
        opened = key
        self.style = style
        self.itemManager = itemManager
        self.backgroundActivity = backgroundActivity
    }

    /// Read-only Background activity of the main conversation. It shares the transcript store and every line renderer,
    /// but never becomes the visible chat and never acknowledges anything as seen.
    let backgroundActivity: Bool

    /// The session this page was opened with (the path's), which `switchTo` records its switches under.
    let opened: SessionKey
    /// The manager of the inbox item this conversation was opened from (`InboxChatRoute`).
    let itemManager: String?

    /// A subagent of this session being looked at instead of the main agent (read-only, same message UI).
    @State var viewing: Subagent?
    @State var takeoverCoordinator = CodexTakeoverCoordinator()
    /// In-place message editing and read-only historical branch viewing (#18238).
    @State var editBranches = ChatRewindEditController()
    /// This view's claim on its subscriptions and on `visibleSession` (another view of the same chat has its own).
    @State var owner = UUID()

    /// What the chat shows: the main agent, or the subagent picked in the agent strip.
    var shownKey: SessionKey { Self.shownKey(key, viewing: viewing) }

    /// The session whose items are on screen: the subagent's own transcript while one is open (its items, images and
    /// full texts are fetched from it, not from the main session).
    static func shownKey(_ key: SessionKey, viewing: Subagent?) -> SessionKey {
        viewing.map { SessionKey(group: key.group, machineID: key.machineID, sessionID: $0.sessionID) } ?? key
    }
    var store: ChatStore { model.chat(shownKey) }
    #if DEBUG || PERF_SIGNPOST
    static let printsChanges = UserDefaults.standard.bool(forKey: "showPerfChanges")
    #endif
    /// The latest time this chat's model operated a Mac (#1343): pre-derived in `ChatStore`'s async `blocks` pipeline
    /// so `ChatView.body` never scans `store.items` (P4/P5, #48751).
    var computerActivity: ComputerActivity? {
        guard let call = store.latestComputerCall else { return nil }
        return ComputerActivity.from(call, chat: shownKey.machineRef, machines: model.namedMachines)
    }
    var session: Session? { model.session(key) }
    /// This chat's side sessions (#7944, `AppModel.sides(of:)`): an Agents chat of its own only, never a hosted one (a
    /// task's sheet, a side's own page).
    var sides: SideSessions { style == .dev && host == nil ? model.sides(of: key) : SideSessions() }
    /// The manager the links tapped here read through: the session's, else (a conversation not listed yet) the inbox
    /// item's it was opened from or the one the Persona page shows it for; nil for the default's.
    var linkManager: String? {
        model.linkManager(session?.manager ?? itemManager ?? (style == .assistant ? model.assistantManagerID : nil), group: key.group)
    }
    /// Unobserved live manager lookup for action closures (`handlers`) invoked on user tap.
    var linkManagerNow: String? {
        model.linkManager(model.latest(key)?.manager ?? itemManager ?? (style == .assistant ? model.assistantManagerID : nil), group: key.group)
    }
    /// The manager this conversation's feed is read from and its cards answer to (`AppModel.feedManager`): its own,
    /// whichever assistant the page shows. nil for the default's and with one manager: that client names none (and
    /// drops the page's current selection, `APIClient.manager`).
    var feedManager: String? { model.feedManager(listed: session, opened: itemManager, group: key.group) }
    nonisolated struct FeedScope: Hashable {
        var key: SessionKey
        var manager: String?
    }
    /// The latest state of the subagent being viewed (the list refreshes with the session).
    var viewedAgent: Subagent? {
        viewing.flatMap { v in (session?.subagents?.first { $0.id == v.id } ?? v).shown(in: model.chat(key).tasks, sessionWorks: sessionWorks) }
    }
    /// The session's subagents, each running or not as its own chat's lines tell it (`Subagent.running(in:)`, #5602):
    /// the session's, also while a subagent's is shown.
    var subagents: [Subagent] {
        let tasks = model.chat(key).tasks, works = sessionWorks
        return (session?.subagents ?? []).map { $0.shown(in: tasks, sessionWorks: works) }
    }
    /// At work, or waiting on the user (a subagent's question stops its session there).
    /// The session's subagents by their call, for their cards (`SubagentCard`).
    var subagentsByCall: [String: Subagent] {
        Dictionary(subagents.compactMap { a in a.toolUseID.map { ($0, a) } }, uniquingKeysWith: { a, _ in a })
    }
    var sessionWorks: Bool { session?.state == .working || session?.state == .needsYou }
    /// Derived incrementally inside `ChatStore`'s async `blocks` pipeline (and synced once per checklist change for
    /// older-node `.session` sources via `ChatSessionPlanDriver`) so `ChatView.body` never scans `store.items`,
    /// re-maps checklist items, or mutates scratch state (P4/P5, #48751).
    var latestPlan: ChatPlan? { store.latestPlan }
    /// The subagents the running exchange waits on (its work line says so).
    var agentsWorking: AgentsWorking? { AgentsWorking.of(subagents, tasks: model.chat(key).tasks) }
    var status: SessionStatus {
        if let a = viewedAgent { return a.running ? .working : .idle }
        return session?.status ?? .unknown
    }

    typealias Body = AnyView

    var body: AnyView {
        buildBody()
    }

    @inline(never) func buildBody() -> AnyView {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ChatView")
        // `-showPerfChanges YES`: what made the page draw again, in the log (docs/apple/mac.md「Measuring hitches on Mac」).
        let _ = Self.printsChanges ? Self._printChanges() : ()
        #endif
        // Build the page sequentially across `@inline(never)` type-erased stages so an unoptimized Debug build never
        // keeps `chatLifecycle` + `chatActivity` + `chatPresentation` + `chatSurface` + `paneContent` + `chatPane`
        // live on the main thread stack simultaneously (#6735, `MainPagesStackTests`). Every stage wraps the same
        // static SwiftUI view tree in `AnyView`, preserving view identity and state.
        let stage0 = buildSwipeablePanes()
        let stage1 = applyChatSurface(stage0)
        let stage2 = applyChatPresentation(stage1)
        let stage3 = applyChatActivityTasks(stage2)
        let stage4 = applyChatSessionModals(stage3)
        let stage5 = applyChatDetailModals(stage4)
        let stage6 = applyChatEnvironmentAndTasks(stage5)
        let stage7 = applyChatSheetModals(stage6)
        let stage8 = applyChatModeConfirmAlert(stage7)
        let stage9 = applyChatLifecycleObservers(stage8)
        return applyChatPageShell(stage9)
            .modifier(ChatImagePresentation(viewing: $viewingImages, zoom: imageZoom) { [model, key] image in
                model.composerInbox[key, default: []].append(image)
            })
            .stackSegment()
    }

    @inline(never) func buildSwipeablePanes() -> AnyView {
        // An iPad's voice chat with a talking-head avatar: its column beside the conversation (#30533). It reads the call
        // itself and takes no room without one; the iPhone's page is as it was.
        if VoicePlatform.isPad, let voice = model.voice {
            return AnyView(HStack(spacing: Theme.Space.flush) {
                voice.avatarColumn(key: key, top: headerRoom)
                swipeablePanes
            })
        }
        return AnyView(swipeablePanes)
    }

    var questionReadOpening: ChatQuestionReadDisplay.Opening? {
        #if os(iOS)
        scratch.questionReadDisplay.opening(for: shownKey)
        #else
        nil
        #endif
    }

    #if os(iOS)
    var questionReadsHub: ChatQuestionReads? {
        guard pane == .chat, !backgroundActivity else { return nil }
        return model.link(shownKey.group)?.questionReads
    }

    var questionReadRoute: ChatQuestionReadRoute {
        .init(key: shownKey, hub: questionReadsHub?.id, isActive: scenePhase == .active)
    }

    func updateQuestionReads(shown: Bool? = nil) {
        let key = shownKey
        scratch.questionReadDisplay.update(shown: shown, key: key, hub: questionReadsHub, isActive: scenePhase == .active)
        if let layout = scratch.questionReadList?.layout { scratch.observeQuestionReads(layout) }
    }
    #endif

    #if os(iOS)
    /// What Full Page draws (#1609): the loaded lines, oldest first, as the list draws them; where the screen was.
    /// Unsent messages, the live text and the composer are not part of it.
    func fullPageDocument() -> ChatFullPage.Document? {
        let lines = currentLines()
        guard !lines.isEmpty, let environment = fullPage.environment, scratch.listFrame.width > 0 else { return nil }
        let visible = Set(scratch.visibleLines)
        let anchor = scratch.atNewest ? nil : lines.first { visible.contains($0.id) }?.id
        return ChatFullPage.Document(lines: lines.map { line in .init(id: line.id, view: AnyView(lineView(line))) },
                                     width: scratch.listFrame.width, background: UIColor(Theme.pageBackground),
                                     environment: environment, anchor: anchor, viewport: scratch.listFrame.height)
    }
    #endif

    /// The chat as a flat list of lines (see `ChatLine`): every message of a turn opens its own exchange — the
    /// message, one work line for what the agent did after it, and the agent's last words before the next message.
    /// The chat's lines, rebuilt only when what they come from changed: the store's blocks, the running turn and
    /// which work lines are open. (Every re-render used to walk the whole history again.)
    /// Projected active or historical branch view (#18238).
    var branchProjection: BranchViewProjection {
        let activeItems = store.itemsWithBranchGroups
        let activeFeed = style == .assistant ? ChatLines.drawnFeed(TasksStore.shared.feed(shownKey.sessionID, includeBeforeClear: store.showingEarlierHistory)) : []
        return editBranches.projection(
            activeItems: activeItems,
            activeFeed: activeFeed,
            tailBranches: store.tailBranches,
            key: shownKey
        )
    }

    /// Pending-history signal for U7 anchor resolution: an explicit earlier pre-clear page still unloaded keeps
    /// missing anchors held while the before-clear history view is active.
    nonisolated static func u7PendingHistory(storeHasMore: Bool, beforeClear: Bool, earlierBefore: Int?) -> Bool {
        if beforeClear, earlierBefore != nil { return true }
        return storeHasMore
    }

    func currentLines() -> [ChatLine] {
        #if DEBUG || PERF_SIGNPOST
        ChatBaseline.count("transcriptProjection")
        #endif
        let historyActive = editBranches.viewingHistory || editBranches.activeEdit?.optimisticCutItemID != nil
        let branchView = historyActive ? branchProjection : nil
        let items = branchView?.visibleItems ?? store.items
        // Frozen: the items up to the snapshot (they are in transcript order); what comes after waits.
        let cut = branchView != nil ? items.count : (frozen.map { f in Self.prefixCount(items) { ($0.seq, $0.part) <= (f.seq, f.part) } } ?? items.count)
        let visibleItems = items.prefix(cut)
        let usesPublishedBlocks = branchView == nil && !(frozen != nil && (cut < items.count || store.isRebuilding))
        let feedWindow: ChatLines.FeedWindow
        if usesPublishedBlocks {
            let window = store.blocksWindow
            feedWindow = ChatLines.feedWindow(
                assistant: style == .assistant,
                viewingBranchHistory: false,
                loadedOnce: window.loadedOnce || window.anchored,
                hasMore: window.hasMore,
                reloadingHistory: store.isReloadingHistory,
                earliestTimestamp: window.earliestTimestamp,
                anchored: window.anchored,
                settledUnanchored: store.unanchoredFeedSettled
            )
        } else {
            feedWindow = ChatLines.feedWindow(
                assistant: style == .assistant,
                viewingBranchHistory: branchView?.viewingHistory == true,
                loadedOnce: store.loadedOnce || store.anchored,
                hasMore: store.hasMore,
                reloadingHistory: store.isReloadingHistory,
                items: visibleItems,
                anchored: store.anchored,
                settledUnanchored: store.unanchoredFeedSettled
            )
        }
        let allFeed: [FeedItem]
        if feedWindow.holdUnanchored {
            allFeed = []
        } else if let branchFeed = branchView?.visibleFeed {
            allFeed = branchFeed
        } else if style == .assistant {
            allFeed = ChatLines.drawnFeed(TasksStore.shared.feed(shownKey.sessionID, includeBeforeClear: store.showingEarlierHistory))
        } else {
            allFeed = []
        }
        let feedEarliest = feedWindow.earliest
        // U7 causal ordering inputs: the loaded transcript items, the conversation's live timeline state and the
        // clear floor mapping (wire clear_floor_seq + 1) with the current settled/error/has-more/before-clear flags.
        let viewingBranchHistory = branchView?.viewingHistory == true
        let u7Conversation = shownKey.sessionID
        let u7Timeline: U7.LiveTimeline? = style == .assistant && branchView == nil
            ? ChatTimelineU7Store.shared.timeline(for: u7Conversation) : nil
        let u7ClearFloorSeq = store.clearFloorSeq ?? TasksStore.shared.feedClearFloorSeq(for: u7Conversation)
        let u7BeforeClear = store.showingEarlierHistory && branchView == nil
        let u7ClearFloor: Int64? = u7BeforeClear ? 0 : U7.clearFloorInclusive(u7ClearFloorSeq.map(Int64.init))
        let u7HasMore = Self.u7PendingHistory(
            storeHasMore: usesPublishedBlocks ? store.blocksWindow.hasMore : store.hasMore,
            beforeClear: u7BeforeClear, earlierBefore: store.earlierBefore
        )
        let u7AuthoritativeTranscript = !(frozen != nil && cut < items.count)
        let u7Error = style == .assistant
            && ((session?.failureReason?.isEmpty == false) || (session?.turnError?.isEmpty == false))
        let u7Settled: Bool = {
            guard style == .assistant else { return false }
            if viewingBranchHistory { return true }
            let ready = store.blocksWindow.anchored || store.anchored || store.unanchoredFeedSettled
            let working = shownRoundActive || status.isActive || !store.liveText.isEmpty
                || !store.pending.isEmpty || !store.arriving.isEmpty
            return ready && !working && !store.isRebuilding && !store.isReloadingHistory
        }()
        let u7Context: ChatLines.U7Context? = style == .assistant
            ? ChatLines.U7Context(
                items: Array(visibleItems), timeline: u7Timeline, settled: u7Settled, error: u7Error,
                hasMore: u7HasMore, clearFloor: u7ClearFloor, beforeClear: u7BeforeClear,
                transcriptAuthoritative: u7AuthoritativeTranscript,
                liveCardIDs: TasksStore.shared.liveOnlyCardIDs(for: u7Conversation),
                stateFeed: TasksStore.shared.feed(u7Conversation)
            )
            : nil
        let kids = model.childRows(shownKey)
        scratch.childRows = kids
        let modes = branchView?.viewingHistory == true ? [] : shownModes(until: frozen == nil ? nil : items[..<cut].last(where: { $0.ts != nil })?.ts ?? .distantPast)
        let childStamp = kids.map { "\($0.key.path):\($0.rev ?? 0):\($0.state.rawValue):\($0.updatedAt?.timeIntervalSince1970 ?? 0)" }.joined(separator: "|")
        let branchStamp = "\(editBranches.selectedBranch?.branchID ?? "")|\(editBranches.activeEdit?.optimisticCutItemID ?? "")|\(editBranches.payloadRevision)|\(store.branchOverlayVersion)"
        #if canImport(PersonaAgentSwitch)
        let engineHistoryKey = (style == .dev && viewing == nil && !backgroundActivity && branchView == nil)
            ? EngineHistoryController.historySignature(session?.engineHistory) : ""
        let engineHistoryVersion = engineHistoryKey.isEmpty ? 0 : engineHistory.version
        #else
        let engineHistoryKey = ""
        let engineHistoryVersion = 0
        #endif
        let liveModelState = branchView?.viewingHistory != true && frozen == nil && viewing == nil
        let askedModel = liveModelState ? ModelNames.effectiveRequestedModel(session: session) : nil
        let replyModelAgent = liveModelState ? session?.agent : nil
        let activeModelFallback = liveModelState ? session?.modelFallback : nil
        let reportedModels = liveModelState ? session?.reportedModels : nil
        let transcript = ChatScratch.Transcript(store, frozenCut: frozen != nil && branchView == nil ? cut : nil)
        let renderedTimelinePolicy = Self.timelineRenderedPolicy(
            assistant: style == .assistant,
            backgroundActivity: backgroundActivity,
            viewingBranchHistory: branchView?.viewingHistory == true,
            policy: hubTimelinePolicy
        )
        #if os(iOS)
        let phoneProcess = ChatLines.usesPhoneProcess(style: style, reading: layout.reading, shellChat: shellChat,
                                                       backgroundActivity: backgroundActivity, viewingChild: viewing != nil,
                                                       inSpace: session?.inSpace == true, history: historyActive)
        // All three presentations of Background activity can be outside the chat's environment.
        // Use the active phone shell as well as the device opt-in, never the sheet's reading layout.
        let phoneActivity = style == .assistant && shownKey == model.assistantMain && viewing == nil && !historyActive
            && session?.inSpace != true && model.usesPhoneChats && (shell ?? (model.tabRouter as? ShellState))?.phoneChats == true
        #else
        let phoneProcess = false
        let phoneActivity = false
        #endif
        // The sheet must classify the same silent rounds, without adopting the chat's disclosure state.
        let splitPolicy = phoneActivity && backgroundActivity ? model.timelineFoldPolicy(for: shownKey) : renderedTimelinePolicy
        let key = ChatScratch.LinesKey(transcript: transcript,
                                       first: items.first?.id, live: branchView?.viewingHistory == true ? nil : (frozen == nil ? liveTurnID : frozen?.live), open: openWork,
                                       runs: openRuns, frozen: branchView != nil ? nil : frozen,
                                       feed: ChatLines.feedKey(allFeed, phoneProcess: phoneProcess, phoneActivity: phoneActivity),
                                       feedEarliest: feedEarliest,
                                       holdUnanchoredFeed: feedWindow.holdUnanchored,
                                       feedCausal: ChatLines.causalFeedKey(allFeed),
                                       feedClearFloor: u7ClearFloor, feedSettled: u7Settled, feedError: u7Error,
                                       feedHasMore: u7HasMore, feedBeforeClear: u7BeforeClear,
                                       feedU7Version: u7Timeline?.version ?? 0,
                                       streaming: branchView?.viewingHistory == true ? false : (drawsLive && (frozen.map { !$0.text.isEmpty } ?? liveShown)),
                                       minimalReplies: minimalReplies,
                                       quietAgents: quietSubagents, workflowCalls: workflowCalls,
                                       day: style == .assistant ? Calendar.current.startOfDay(for: .now) : nil,
                                       supervision: openSupervision, active: branchView?.viewingHistory == true ? false : shownRoundActive, background: foldsBackground,
                                       compactBackgroundSources: style == .assistant && shownKey == model.assistantMain && !backgroundActivity,
                                       foldRoutineRelayReplies: foldRoutineRelayReplies, latestReplyNeedsAttention: latestReplyNeedsAttention,
                                       detachBackground: detachBackground,
                                       closeout: branchView?.viewingHistory == true ? false : (shownCloseout != nil), children: childStamp, modes: modes.map { "\($0.kind)@\($0.at.timeIntervalSince1970)" },
                                       turnChanges: showsTurnChanges, cwd: showsTurnChanges ? (session?.cwd ?? "") : "",
                                       processLayout: messageProcessLayout,
                                       botmuxMode: botmuxMode, botmuxSession: isBotmuxSession, branchStamp: branchStamp,
                                       collaborationRoles: model.collaborationRolesEnabled(for: shownKey),
                                       engineHistoryKey: engineHistoryKey, engineHistoryVersion: engineHistoryVersion,
                                       askedModel: askedModel, replyModelAgent: replyModelAgent,
                                       activeModelFallback: activeModelFallback,
                                       reportedModels: reportedModels,
                                       backgroundFolds: backgroundFoldStateStem, activePending: pendingBackgroundFold,
                                       timelinePolicyFingerprint: splitPolicy?.fingerprint ?? "",
                                       timelineEntriesVersion: store.timelineEntriesVersion,
                                       feedTimelineEntriesVersion: TasksStore.shared.timelineEntriesVersion(for: shownKey.sessionID))
        let scope = readingScope
        if scratch.linesKey == key, scratch.reading.scope == scope { return scratch.lines }
        var blocks = store.blocks
        if branchView != nil {
            blocks = ChatStore.rebuild(items, settled: nil).blocks
        } else if frozen != nil, cut < items.count || store.isRebuilding {
            blocks = scratch.frozenBlocks(in: store, cut: cut)
        }
        if blocks.isEmpty && allFeed.isEmpty && modes.isEmpty && engineHistoryKey.isEmpty {
            #if canImport(PersonaAgentSwitch)
            scratch.nextEngineWindow = nil
            #endif
            scratch.lines = []
            scratch.reading.commit([], scope: scope, style: style, visible: scratch.visibleLines)
            scratch.planRowIDs = [:]
            scratch.liveReplyBefore = nil
            scratch.cardReplyPlaces = [:]
            scratch.linesKey = key
            return []
        }
        var builder = lineBuilder
        builder.phoneProcess = phoneProcess
        builder.phoneActivity = phoneActivity
        builder.processLayout = key.processLayout
        builder.collaborationRoles = key.collaborationRoles
        builder.backgroundFoldStates = store.backgroundFoldStates
        builder.activePending = key.activePending
        builder.timelinePolicy = renderedTimelinePolicy
        builder.timelineEntries = store.timelineEntries
        let evidence = builder.feedEvidence(style == .assistant && (!backgroundActivity || phoneActivity)
                                            ? TasksStore.shared.timelineEntries(for: shownKey.sessionID) : [])
        var seen = model.childIndex.seen
        builder.childPlaces = ChildSessions.places(kids, seen: &seen)
        model.childIndex.seen = seen
        builder.childSessions = Dictionary(kids.map { ($0.key, $0) }, uniquingKeysWith: { _, newer in newer })
        builder.historyComplete = store.loadedOnce && !store.hasMore
        let presentation: ChatLines.Presentation = backgroundActivity ? .backgroundActivity : .timeline
        let projection = builder.projection(Self.debugTrim(blocks), live: key.live, streaming: key.streaming,
                                            presentation: presentation, activityPolicy: splitPolicy)
        let feed = projection.feed(allFeed, for: presentation, evidence: evidence)
        var lines = backgroundActivity ? projection.activity : projection.timeline
        if NativeTemplateStore.shared.plainMainChat, !layout.reading, style == .assistant, !backgroundActivity {
            // Questions, replies and work needing the owner. Finished patrols and briefings stay in Background activity;
            // a live supervision round, plans, tasks, live cards and errors remain in the main timeline (#17129).
            lines = lines.filter { line in
                switch line.content {
                case .supervision(_, _, let live, _): live
                case .feed(let item): ![FeedItem.Kind.brief, .today, .inboxSuggestion].contains(item.kind)
                default: true
                }
            }
        }
        lines = ModelChanges.mark(lines)
        lines = ModelChanges.markReplyModels(lines, asked: askedModel, replyModelAgent: replyModelAgent,
                                             activeModelFallback: activeModelFallback, stale: !liveModelState,
                                             reportedModels: reportedModels)
        #if os(iOS)
        // An Agent's long finished answers as several rows: one row many screens tall stuttered whenever it was on
        // screen (#4970). Persona's own conversation keeps its boxed answers whole.
        if style == .dev { lines = ChatLines.splitAnswers(lines) }
        #endif
        #if canImport(PersonaAgentSwitch)
        if style == .dev, viewing == nil, !backgroundActivity, branchView == nil {
            if let s = session, !engineHistoryKey.isEmpty {
                let currentState: HistorySourceState = store.historyNotFound ? .unavailable
                    : (store.isLoadingOlder || !store.loadedOnce) ? .loading : .ready(hasMore: store.hasMore)
                let splitOnIOS: Bool
                #if os(iOS)
                splitOnIOS = true
                #else
                splitOnIOS = false
                #endif
                let stitched = engineHistory.stitchedLines(
                    session: s,
                    currentItems: Array(visibleItems),
                    currentState: currentState,
                    liveLines: lines,
                    builder: builder,
                    liveID: key.live,
                    streaming: key.streaming,
                    splitAnswers: splitOnIOS
                )
                lines = stitched.lines
                scratch.nextEngineWindow = stitched.nextWindow
            } else {
                scratch.nextEngineWindow = nil
                lines = EngineHandoffExtract.insertDividers(lines, sourceSessionID: shownKey.sessionID)
            }
        } else {
            scratch.nextEngineWindow = nil
        }
        #endif
        // The permission mode changes the hub recorded (#10297), each at the end of the exchange it happened in; while
        // older history is still to load, one from before the first loaded item waits for it.
        if !key.modes.isEmpty {
            lines = ChatLines.mergeModeChanges(lines, modes, earliest: store.hasMore ? items.lazy.compactMap(\.ts).first ?? .distantFuture : nil)
        }
        if style == .assistant { // docs/assistant/unified-entry.md: the hub's items, quick results, a line for each day
            if backgroundActivity {
                lines = ChatLines.quickResults(ChatLines.mergeActivityFeed(lines, feed, earliest: feedEarliest))
            } else {
                // Dispatch links have no instruction list. Keep Persona's hand-offs as their own folded lines instead
                // of hiding them as though a full task card still rendered them (#3711).
                lines = builder.assistantTimeline(lines, feed: feed, earliest: feedEarliest,
                                                  compactBackgroundSources: key.compactBackgroundSources,
                                                  evidence: evidence, streaming: key.streaming, u7: u7Context)
            }
        }
        lines = ChatLines.sourceRuns(lines, compactBackgroundSources: key.compactBackgroundSources)
        // The card in the header says the closeout (#3612): the reply that carried the raw block shows without it.
        if key.closeout { lines = ChatLines.hidingCloseout(lines) }
        if key.minimalReplies, frozen == nil, !historyActive, !scratch.lines.isEmpty,
           scratch.linesKey?.transcript.session == key.transcript.session, scratch.linesKey?.minimalReplies == true,
           let answer = lines.last(where: { if case .row(let r) = $0.content { r.isAnswer } else { false } }),
           !scratch.lines.reversed().contains(where: { $0.id == answer.id }) {
            scratch.revealingReply = (answer.id, .now.addingTimeInterval(Theme.Motion.revealTime))
        }
        scratch.lines = lines
        if !lines.isEmpty, scratch.presentationActive { SDKOperations.chatLinesReady(shownKey, lines.count) } // #40918
        scratch.processParents = phoneProcess ? Dictionary(lines.compactMap { line in
            line.processParentID.map { (line.id, $0) }
        }, uniquingKeysWith: { first, _ in first }) : [:]
        scratch.reading.commit(lines, scope: scope, style: style, visible: scratch.readingLines)
        scratch.planRowIDs = Dictionary(lines.compactMap { line in line.plan.map { ($0.callID, line.id) } },
                                        uniquingKeysWith: { _, newer in newer })
        scratch.liveReplyBefore = key.processLayout == nil ? nil : lines.last(where: \.liveReplyBefore)?.id
        scratch.cardReplyPlaces = CardReplyPlacement.places(in: lines)
        scratch.linesKey = key
        ChatTrace.shared.note(shownKey, ChatTrace.screen(lines, live: key.minimalReplies ? 0 : store.liveText.count,
                                                         streaming: key.streaming, running: key.live != nil,
                                                         frozen: frozen != nil, withheld: items.count - cut))
        return lines
    }

    /// This chat's mode changes (`loadModeChanges`); frozen (the user reading back), only those up to `until`, the time
    /// of the last item shown: what came after waits with the rest.
    func shownModes(until: Date?) -> [APIClient.ModeChange] {
        guard style == .dev, let m = modeChanges, m.key == shownKey else { return [] }
        guard let until else { return m.changes }
        return m.changes.filter { $0.at <= until }
    }

    /// The main conversation and the leader conversations fold their background rounds while the hub's switch is on
    /// (docs/apple/ios.md "Background rounds", #6595).
    var foldsBackground: Bool {
        ChatLines.foldsBackground(assistant: style == .assistant, conversation: shownKey.sessionID,
                                  main: model.assistantMain?.sessionID, on: model.backgroundFolded(for: shownKey.group),
                                  leaders: Set(model.assistantLeaders))
    }

    /// Server-side timeline policy for the current conversation (independent of local branch-history viewing so
    /// opening/closing an edited message's historical branch never triggers a transcript reload).
    var hubTimelinePolicy: UIPlacementTimelinePolicy? {
        guard !backgroundActivity, style == .assistant else { return nil }
        return model.timelineFoldPolicy(for: shownKey)
    }

    nonisolated static func timelineReloadFingerprint(
        assistant: Bool,
        backgroundActivity: Bool,
        viewingBranchHistory: Bool,
        policy: UIPlacementTimelinePolicy?
    ) -> String {
        guard assistant, !backgroundActivity else { return "" }
        return UIPlacementTimelinePolicy.reloadFingerprint(policy: policy,
                                                           viewingBranchHistory: viewingBranchHistory)
    }

    nonisolated static func timelineRenderedPolicy(
        assistant: Bool,
        backgroundActivity: Bool,
        viewingBranchHistory: Bool,
        policy: UIPlacementTimelinePolicy?
    ) -> UIPlacementTimelinePolicy? {
        guard assistant, !backgroundActivity else { return nil }
        return UIPlacementTimelinePolicy.renderedPolicy(policy: policy, viewingBranchHistory: viewingBranchHistory)
    }

    var latestReplyNeedsAttention: Bool {
        ChatLines.needsReplyAttention(session)
    }

    var foldRoutineRelayReplies: Bool {
        style == .assistant && shownKey == model.assistantMain && model.assistantConfig?.foldRoutineRelayReplies == true
    }

    var detachBackground: Bool {
        style == .assistant && shownKey == model.assistantMain && model.assistantConfig?.mainBackgroundToNotifications == true
    }

    /// A later turn must not make a frozen historical question look like a live one.
    var shownRoundActive: Bool { frozen.map { $0.live != nil } ?? status.isActive }

    /// Completed Agent exchanges show the Changed Files card (never Assistant conversations or subagent views), only while
    /// Settings › Agent › "Changed files after each reply" is on: the hub's switch, off by default and on a hub without it
    /// (#23287). Off, the card is neither built nor counted.
    var showsTurnChanges: Bool {
        style == .dev && session?.assistant == false && viewing == nil && model.link(key.group)?.agentsDisplay.turnChangesOn == true
    }

    var messageProcessLayout: MessageProcessLayout? {
        #if os(iOS)
        guard let projection = model.link(shownKey.group)?.messageProcessProjection else { return nil }
        let layout = MessageProcessLayout(projection, on: HubLink.placementScope)
        return layout == Self.nativeMessageProcessLayout ? nil : layout
        #else
        return nil
        #endif
    }

    static let nativeMessageProcessLayout = MessageProcessLayout(nil, on: .iPhone)

    /// Whether the Changed Files card can open branch review for this session (unobserved live lookup for action closures).
    var canReviewTurnChangesNow: Bool {
        #if os(iOS)
        showsTurnChanges && model.features(key.group).contains("git_review") && !(model.latest(key)?.cwd ?? "").isEmpty
        #else
        false
        #endif
    }

    /// Whether the Changed Files card can open branch review for this session.
    var canReviewTurnChanges: Bool {
        #if os(iOS)
        showsTurnChanges && model.features(key.group).contains("git_review") && !(session?.cwd ?? "").isEmpty
        #else
        false
        #endif
    }

    /// What builds the lines from the blocks, with what is open now.
    var lineBuilder: ChatLines {
        ChatLines(openWork: openWork, openAll: Self.debugOpenAll, openRuns: openRuns,
                  openAllRuns: Self.debugOpenRuns, botmuxMode: botmuxMode, botmuxSession: isBotmuxSession,
                  chipRuns: StyleSpec.current.components == .beautiful,
                  foldsIntoRun: foldsIntoRun, includeTurnChanges: showsTurnChanges,
                  turnChangesCwd: showsTurnChanges ? session?.cwd : nil,
                  foldSupervision: style == .assistant, foldBackground: foldsBackground,
                  main: shownKey.sessionID == model.assistantMain?.sessionID,
                  foldRoutineRelayReplies: foldRoutineRelayReplies, detachBackground: detachBackground,
                  latestReplyNeedsAttention: latestReplyNeedsAttention,
                  openSupervision: openSupervision, openAllSupervision: Self.debugOpenSupervision, active: shownRoundActive,
                  minimalReplies: minimalReplies, backgroundFoldStates: store.backgroundFoldStates)
    }

    /// Live pending approval/decision/plan ids for fail-visible active cards and open plans.
    var pendingBackgroundFold: BackgroundFoldPending {
        var pending = BackgroundFoldPending()
        for interaction in model.interactions(for: shownKey) {
            pending.interactionIDs.insert(interaction.id)
            if let id = interaction.toolUseID, !id.isEmpty { pending.toolUseIDs.insert(id) }
        }
        for plan in TasksStore.shared.plans.values where plan.conversation == shownKey.sessionID && plan.state == .open {
            pending.planIDs.insert(plan.id)
        }
        return pending
    }

    /// Small digest of session-memory background fold expansions, so loading or appending details rebuilds the lines.
    var backgroundFoldStateStem: String {
        store.backgroundFoldStates.keys.sorted().map { key in
            switch store.backgroundFoldStates[key] {
            case .some(.loading): return "\(key)=L"
            case .some(.failed): return "\(key)=F"
            case .some(.loaded(let loaded)):
                return "\(key)=\(loaded.items.count):\(loaded.items.last?.id ?? ""):\(loaded.more ? 1 : 0):\(loaded.nextFrom ?? -1)"
            case .none: return ""
            }
        }.joined(separator: "|")
    }

    /// Loads every unloaded server background fold member when its group opens.
    func loadBackgroundFolds(in members: [BackgroundFoldMember]) {
        for member in members {
            guard case .serverFold(let fold) = member, store.backgroundFoldStates[fold.id] == nil else { continue }
            let key = shownKey
            Task { _ = await model.expandBackgroundFold(key, fold) }
        }
    }

    /// Opens or closes a background fold group and starts loading its server fold members the first time it opens.
    func toggleBackgroundGroup(_ id: String, members: [BackgroundFoldMember]) {
        let opening = !isSupervisionOpen(id)
        Haptics.tap()
        toggleInPlace(pin, id, animation: Theme.Motion.state, closing: !opening) { flipSupervision(id) }
        if opening { loadBackgroundFolds(in: members) }
    }
    func isOpen(_ work: String) -> Bool { lineBuilder.isOpen(work, live: false) }
    func isOpen(_ work: String, live: Bool) -> Bool { lineBuilder.isOpen(work, live: live) }
    /// Opens or folds a work line from wherever it is (including a jump to a step).
    func flipWork(_ id: String) {
        if openWork.contains(id) { openWork.remove(id) } else { openWork.insert(id) }
    }

    func isSupervisionOpen(_ id: String) -> Bool {
        openSupervision.contains(id) != Self.debugOpenSupervision
    }

    /// Jumping inside a record opens its enclosing work disclosure too. No automatic opening on receipt.
    func revealRecord(_ id: String) {
        if let owner = ChatLines.processOwner(of: id, in: scratch.lines), !isOpen(owner) { flipWork(owner) }
        if !isSupervisionOpen(id) { flipSupervision(id) }
    }

    func flipSupervision(_ id: String) {
        if openSupervision.contains(id) { openSupervision.remove(id) } else { openSupervision.insert(id) }
    }

    func isRunOpen(_ id: String) -> Bool { openRuns.contains(id) != Self.debugOpenRuns }
    func runID(holding call: String, group: String, items: [WorkItem]) -> String? {
        lineBuilder.runID(holding: call, group: group, items: items)
    }
    func foldsIntoRun(_ call: ToolCall) -> Bool {
        if call.id.hasPrefix(ChildSessions.callPrefix) { return false } // a child session's card stays its own step
        if SubagentCard.isAgent(call) { return false } // its card is a line of its own
        guard let id = call.use.toolUseID else { return true }
        if WorkflowCallCard.staysOut(call, listed: workflowCalls) { return false } // its run's card (#3436)
        return !store.tasks.started.contains(id) && store.tasks.notes[id] == nil
    }

    /// The background subagents the hub says stopped: a card's state that is not in the chat's items (`LinesKey`).
    var quietSubagents: Set<String> { Set(subagentsByCall.filter { !$0.value.running }.keys) }
    /// Listed Workflow calls keep their own cards inside opened work summaries, outside chip runs (`LinesKey`).
    var workflowCalls: Set<String> { Set((session?.workflows ?? []).compactMap(\.toolUseID)) }

    static func foldAPIErrors(_ lines: [ChatLine]) -> [ChatLine] { ChatLines.foldAPIErrors(lines) }

    /// How many leading elements satisfy `pred` (true for a prefix, then false): a binary search.
    static func prefixCount(_ items: [Item], _ pred: (Item) -> Bool) -> Int {
        var lo = 0, hi = items.count
        while lo < hi {
            let mid = (lo + hi) / 2
            if pred(items[mid]) { lo = mid + 1 } else { hi = mid }
        }
        return lo
    }

    #if DEBUG
    /// Opens and folds a work line from its header, then from Collapse under its steps, logging how far the header and the
    /// reply under the steps moved on screen (both should be 0).
    func foldProbe() async {
        func pause() async { try? await Task.sleep(for: .seconds(1.5)) }
        // Puts a line's top at a fraction of the list on screen: jump near, then correct by what is measured.
        func bring(_ id: String, to f: CGFloat) async {
            position.scrollTo(id: id, anchor: UnitPoint(x: 0.5, y: 1 - f))
            for _ in 0..<6 {
                try? await Task.sleep(for: .milliseconds(250))
                guard let now = scratch.lineY[id], Set(scratch.visibleLines).contains(id) else { continue }
                let target = scratch.listFrame.minY + scratch.listFrame.height * f
                if abs(target - now) < 1 { break }
                scrollList(to: chrome.offset + (target - now))
            }
            await pause()
        }
        try? await Task.sleep(for: .seconds(6))
        var log: [String] = []
        for kind in ["w-"] {
            // The newest work line of this kind with steps, brought into view.
            let newest = currentLines().last { if case .work(let id, let items, _, _, _) = $0.content { id.hasPrefix(kind) && !items.isEmpty } else { false } }
            guard let w = newest?.id else { log.append("no \(kind) work line"); continue }
            await bring(w, to: 0.3)
            guard let y0 = scratch.workHeadY[w], Set(scratch.visibleLines).contains(w) else { log.append("\(w) not on screen"); continue }
            toggleWork(w, fromHeader: true); await pause()
            let y1 = scratch.workHeadY[w] ?? .nan
            toggleWork(w, fromHeader: true); await pause()
            let y2 = scratch.workHeadY[w] ?? .nan
            log.append("header \(w) at \(Int(y0)): opening moved it \(Int(y1 - y0)), folding \(Int(y2 - y0))")
            toggleWork(w, fromHeader: true); await pause()
            let lines = currentLines()
            guard let e = lines.firstIndex(where: { $0.id == w + "-end" }), e + 1 < lines.count else { log.append("no line after the steps"); continue }
            let reply = lines[e + 1].id
            await bring(w + "-end", to: 0.4)
            let r0 = scratch.lineY[reply] ?? .nan, end0 = scratch.lineY[w + "-end"] ?? .nan
            toggleWork(w, fromHeader: false); await pause()
            let r1 = scratch.lineY[reply] ?? .nan
            log.append("收起 at \(Int(end0)), reply at \(Int(r0)): folding moved the reply \(Int(r1 - r0)); header now \(Int(scratch.workHeadY[w] ?? .nan))") // i18n-ignore
        }
        if let dir = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask).first {
            try? log.joined(separator: "\n").write(to: dir.appending(path: "fold.txt"), atomically: true, encoding: .utf8)
        }
        // Left open with Collapse in the middle of the screen, for screenshots.
        if let w = currentLines().last(where: { if case .work(let id, let items, _, _, _) = $0.content { id.hasPrefix("w-") && !items.isEmpty } else { false } })?.id {
            toggleWork(w, fromHeader: false); await pause()
            await bring(w + "-end", to: 0.5)
        }
    }
    #endif

    #if DEBUG
    /// `-showUnfoldLab YES` with `-unfoldTrace YES`: the newest work line opened and folded from its header twice at the
    /// newest end, then twice with the list 40 pt into the history (reading), 2.5 s apart, each measured by
    /// `UnfoldTrace`: what `UnfoldTests` taps on iOS, for the Mac, which has no UI tests.
    func unfoldLab() async {
        func pause() async { try? await Task.sleep(for: .seconds(2.5)) }
        try? await Task.sleep(for: .seconds(8))
        let newest = currentLines().last { if case .work(let id, let items, _, _, _) = $0.content { id.hasPrefix("w-") && !items.isEmpty } else { false } }
        guard let w = newest?.id else { return print("UNFOLD lab: no work line") }
        for _ in 0..<4 { toggleWork(w, fromHeader: true); await pause() }
        userScrolled = true
        setFollow { $0.read() }
        // 40 pt into the history: reading, its header still on a Mac window's screen.
        scrollList(to: chrome.offset + 40)
        await pause()
        print("UNFOLD lab reading: header at \(Int(scratch.workHeadY[w] ?? -1)), newest end \(scratch.atNewest ? "here" : "away")")
        for _ in 0..<4 { toggleWork(w, fromHeader: true); await pause() }
        print("UNFOLD lab done")
    }

    /// Scrolls into the history while the agent keeps working (`MOCK_STREAM=1`), then logs, every 2 s, where a line on
    /// screen is and how many items have arrived (the line must not move); back at the newest, the new lines show.
    func freezeProbe() async {
        try? await Task.sleep(for: .seconds(8)) // a big chat takes a moment to load and lay out
        userScrolled = true
        setFollow { $0.read() }
        scrollList(to: chrome.offset + 260)
        try? await Task.sleep(for: .seconds(1.5))
        var log: [String] = []
        defer {
            if let dir = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask).first {
                try? log.joined(separator: "\n").write(to: dir.appending(path: "freeze.txt"), atomically: true, encoding: .utf8)
            }
        }
        let mid = scratch.listFrame.midY
        // The measured line nearest the middle of the list (rows report their position while on screen).
        let onScreen = scratch.lineY.filter { scratch.listFrame.minY < $0.value && $0.value < scratch.listFrame.maxY }.map(\.key)
        guard let id = onScreen.min(by: { abs((scratch.lineY[$0] ?? .infinity) - mid) < abs((scratch.lineY[$1] ?? .infinity) - mid) }),
              let y0 = scratch.lineY[id] else {
            log.append("no line on screen (visible \(scratch.visibleLines.count), measured \(scratch.lineY.count), list \(scratch.listFrame), lines \(currentLines().count))")
            return
        }
        let n0 = store.items.count
        log.append("watching \(id) at \(Int(y0)) with \(n0) items")
        var moved = 0
        for _ in 0..<8 {
            try? await Task.sleep(for: .seconds(2))
            let y = scratch.lineY[id] ?? .nan
            moved = max(moved, Int(abs(y - y0)))
            log.append("items \(store.items.count), line at \(Int(y)) (moved \(Int(y - y0)))")
        }
        setFollow { $0.follow() }
        scrollToEnd()
        try? await Task.sleep(for: .seconds(2))
        let newest = currentLines().last?.id ?? ""
        let newestY = scratch.lineY[newest] ?? .nan
        log.append("RESULT: \(store.items.count - n0) items arrived while reading, line moved at most \(moved)pt; back at the newest: last line \(newest) on screen \(scratch.listFrame.minY < newestY && newestY < scratch.listFrame.maxY)")
    }
    #endif

    /// Links on the wide Assistant stack are values so a sidebar pick can clear their details.
    func openLinkedDetail(_ page: HubLinkSheet) {
        if taskDetailByValue, let splitPush {
            splitPush.push(page)
        } else {
            hubSheet = page
        }
    }

    /// Opens a port of this conversation's machine: the phone listens for it and the sheet loads it from there; a
    /// port nothing listens on any more says so (its badge turns gray).
    /// A link to a page of a paired hub the app has itself (HubPageLink, #2696: the assistant's links to an agent, a
    /// conversation, a task, maybe one of its messages) opens that page here, not the web page. False: not one, or
    /// one the app cannot place (a conversation of a group whose assistant it does not know, another hub's task);
    /// the link opens as before.
    func openHubPage(_ url: URL) -> Bool {
        guard let (group, page) = model.hubPage(url, preferring: key.group) else { return false }
        let target: SessionKey
        let item: String?
        switch page {
        case .todo(let id):
            guard TodosLogic.isOnTodosHub(sessionGroup: group, hubGroup: model.hub?.group) else { return false }
            #if os(iOS)
            if model.returnToStartIfHidden(.todos) { return true }
            Haptics.tap()
            // To-dos split (#24893): on its own side of the To-dos place
            if TodosSplit.openTodo(id, model: model) { return true }
            #else
            Haptics.tap()
            #endif
            openLinkedDetail(.todo(id))
            return true
        case .agent(let machine, let session, let at):
            target = model.linkedSession(group, machine: machine, session: session)
            item = at
        case .conversation(let id, let at):
            guard let k = model.linkedConversation(group, id: id) else { return false }
            target = k
            item = at
        default:
            // Any other page of the route table (#9926): where the app has it, a detail over this chat.
            guard let opened = model.openHubPage(page, group: group) else { return false }
            Haptics.tap()
            if case .sheet(let page) = opened { openLinkedDetail(page) }
            return true
        }
        Haptics.tap()
        if target == key || target == shownKey { // this chat: only to the message
            if let item {
                entry = .message(item)
                scratch.entryPages = 0
                landEntry(currentLines())
            }
            return true
        }
        if case .agent = page {
            model.openLinkedAgent(target, item: item)
        } else {
            model.openLinked(target, item: item)
        }
        return true
    }

    /// The session's dev servers to preview (#150): an Agent chat on a computer whose hub has previews (the iPhone; the
    /// iPad keeps the card too, the Mac app is frozen).
    var canPreview: Bool {
        #if os(iOS)
        guard style == .dev, let s = session, s.assistant != true, !s.cwd.isEmpty,
              model.api(key.group)?.config.isDemo == false else { return false }
        return model.features(key.group).contains(PreviewLogic.feature)
        #else
        false
        #endif
    }

    /// Opens a port of the session's computer in the link card; `name`: the dev server it is (the card's subtitle).
    func openPort(_ l: PortLink, name server: String? = nil) {
        let machine = key.machineRef
        Task {
            do {
                let url = try await model.forwardedURL(l, machine: machine)
                let name = model.machine(machine)?.title ?? machine.id
                let named = server.flatMap { $0 == ":\(l.port)" ? nil : $0 }
                link = LinkTarget(url: url, forwarded: "\(name) :\(l.port)" + (named.map { " · \($0)" } ?? ""))
            } catch {
                model.toast = Toast(error.localizedDescription, style: .error)
            }
        }
    }

    /// What this render's actions do (`ChatActions`).
    /// The chat's actions for its rows (`ChatActions`). Built in a few functions of their own (#24562): unoptimized,
    /// making each closure holds a copy of this view on the stack, and all of them in one function reserved 250 KB on
    /// entry, which took the session page's first render past its budget (`MainPagesStackTests`).
    var handlers: ChatActions.Handlers {
        var h = ChatActions.Handlers()
        fileAndLinkHandlers(&h)
        imageHandlers(&h)
        jumpHandlers(&h)
        reviewHandlers(&h)
        return h
    }

    @inline(never) func fileAndLinkHandlers(_ h: inout ChatActions.Handlers) {
        h.openFile = { [model, key] path in file = FileRef(group: key.group, machineID: key.machineID, path: path, cwd: model.latest(key)?.cwd) }
        h.openFileAt = { [model, key] path, line in
            file = FileRef(group: key.group, machineID: key.machineID, path: path, cwd: model.latest(key)?.cwd, line: line)
        }
        // A link to this machine's localhost is one of its ports, opened through the hub (docs/operations/ports.md).
        // The hub's own pages first: a hub on the agent's machine (or the phone's localhost, a mock) would read as a port.
        h.openLink = { [model, key] url in
            if openHubPage(url) { return }
            if let l = PortLinks.link(url, hostnames: model.hostnames(of: key.machineRef)) { openPort(l) } else { link = LinkTarget(url: url, manager: linkManagerNow) }
        }
        h.openPort = { openPort($0) }
        h.openAppLink = { openHubPage($0) }
    }

    @inline(never) func imageHandlers(_ h: inout ChatActions.Handlers) {
        h.viewImages = { if viewingImages == nil { viewingImages = $0 } }
        h.attachImage = { [model, key] img in model.composerInbox[key, default: []].append(img) }
        h.loadImage = { [model, key] path in
            guard let f = try? await model.api(key.group)?.file(machine: key.machineID, path: path, cwd: nil), let data = f.data else { return nil }
            return ImagePayload(mime: f.mime ?? "image/jpeg", data: data)
        }
        // The session on screen: a subagent's items live in its own transcript.
        h.loadFullText = { [model, shownKey] id in
            guard let api = model.api(shownKey.group) else { throw CancellationError() }
            return try await api.fullItem(shownKey, id: id).text ?? ""
        }
    }

    @inline(never) func jumpHandlers(_ h: inout ChatActions.Handlers) {
        h.openSubagent = { toolUseID in
            if let a = model.latest(key)?.subagents?.first(where: { $0.toolUseID == toolUseID }) {
                if host == nil {
                    overviewUI.openDetail(.embedded(parent: key, agent: a), fromOverview: false)
                } else {
                    view(a)
                }
            }
        }
        h.openWorkflowAgent = { openWorkflowAgent($0) }
        h.openPlan = { plan in
            historicalPlan = plan.callID == latestPlan?.callID ? nil : plan
            planOpen = true
        }
        h.openFold = openFold
        h.jumpToCall = { jumpToCall($0) }
        h.jumpToCardLine = { jumpToLine($0) }
        h.openQuote = { jumpToQuoted($0) }
    }

    @inline(never) func reviewHandlers(_ h: inout ChatActions.Handlers) {
        h.openTurnBranchReview = {
            #if os(iOS)
            if TurnReviewRouting.route(targetFile: nil, canReview: canReviewTurnChangesNow, cwd: model.latest(key)?.cwd) == .review(targetFile: nil) {
                actions.pendingReviewFallback = nil
                reviewRequest = ReviewRequest(scope: .branch)
            }
            #endif
        }
        h.openTurnChangedFile = { [model, key] changed in
            switch TurnReviewRouting.route(targetFile: changed.path, canReview: canReviewTurnChangesNow, cwd: model.latest(key)?.cwd) {
            case .review(let target):
                #if os(iOS)
                actions.pendingReviewFallback = nil
                reviewRequest = ReviewRequest(scope: .branch, targetFile: target)
                #else
                file = FileRef(group: key.group, machineID: key.machineID, path: target ?? changed.path, cwd: model.latest(key)?.cwd)
                #endif
            case .file(let path):
                file = FileRef(group: key.group, machineID: key.machineID, path: path, cwd: model.latest(key)?.cwd)
            case .none:
                break
            }
        }
    }

    /// Folds or opens a work line without moving what you were reading. In the upside-down list the newest end holds
    /// still on its own: folding from Collapse under the last step leaves the reply below it where it was. From the header,
    /// the header stays under the finger instead (what is above it holds still; the reply comes up to meet it).
    /// Scrolls to a vertical offset, keeping the horizontal one (see `ChatScratch.offsetX`).
    func scrollList(to y: CGFloat) {
        position.scrollTo(point: CGPoint(x: scratch.offsetX, y: y))
    }

    #if DEBUG
    /// `-showAutoScroll`'s jumps to `y` pt from the newest end: on the list as the chat jumps (`ChatJumpRun`), or with
    /// `-showSwiftUIJumps YES` as SwiftUI's animated scroll (eased over `seconds`, else the chat's standard motion).
    func debugJump(to y: CGFloat, seconds: Double?) {
        if !Self.swiftUIJumps, let list = pin.list {
            position = ScrollPosition(idType: String.self)
            jumpRun.start(list, to: .offset(ChatJumpRun.newest(list) + y)) {}
            return
        }
        withAnimation(seconds.map { .easeOut(duration: $0) } ?? Theme.Motion.standard) { scrollList(to: y) }
    }
    #endif

    /// Folds or opens a work line. From its header, the header stays under the finger (`ChatPin`), through the steps
    /// arriving from the hub after the tap; from Collapse under the last step, the flipped list keeps the reply below where
    /// it was on its own. No animation: hundreds of rows animating out left blank frames behind. Folding is at once too:
    /// the steps used to fade away first, their space held, and for a fifth of a second the screen showed a fading copy
    /// of them over a blank (#3005).
    func toggleWork(_ id: String, fromHeader: Bool, run: Bool = false) {
        Haptics.tap()
        let wasOpen = run ? isRunOpen(id) : isOpen(id)
        #if DEBUG
        UnfoldTrace.shared.begin("\(run ? "run" : "work") \(wasOpen ? "fold" : "open")", height: { [weak pin] in pin?.contentHeight },
                                 drawn: { Self.drawnTop(id) }) { [weak pin] in
            pin?.screenY(id)
        }
        #endif
        // Its steps fade in as they appear, unless the list is at its newest end: the steps come in there first and the
        // pin brings the header back a frame later, and for that frame the screen held nothing but steps still fading in:
        // blank (#754). They show at once instead.
        if !run { revealUntil[id] = wasOpen || scratch.atNewest ? nil : .now.addingTimeInterval(Self.stepsArrive) }
        changeWork(id, fromHeader: fromHeader, run: run, wasOpen: wasOpen)
    }

    /// How long after opening a work line its steps may still arrive (and reveal themselves): the pin's hold.
    static let stepsArrive: TimeInterval = 1.5

    /// Opens or closes a run of chips like a work line: its calls fade in under it, or go at once. They are already
    /// loaded, so only the ones appearing in this pass fade in (`revealUntil` of the work line, briefly).
    func toggleRun(_ id: String) {
        let line = id.components(separatedBy: "/run-")[0] // a run's id is "<work line>/run-<first call>"
        let wasOpen = isRunOpen(id)
        #if DEBUG
        UnfoldTrace.shared.begin("run \(wasOpen ? "fold" : "open")", height: { [weak pin] in pin?.contentHeight },
                                 drawn: { Self.drawnTop(id) }) { [weak pin] in pin?.screenY(id) }
        #endif
        Haptics.tap()
        if !wasOpen { revealUntil[line] = max(revealUntil[line] ?? .distantPast, .now.addingTimeInterval(Theme.Motion.revealTime)) }
        changeWork(id, fromHeader: true, run: true, wasOpen: wasOpen)
    }

    func changeWork(_ id: String, fromHeader: Bool, run: Bool, wasOpen: Bool) {
        invalidateScrollWork()
        // A work line or a run of chips is a row like any other (`ChatFollow.toggledRow`, #3757). In the middle it stays
        // where it is, folded too, until the user takes the list, taps ↓ or sends: handed to the usual hold, following
        // came back 1.5 s later and took the list to the newest end (the tapped chips up by what opened under them,
        // BeautifulUI, 119–381 pt, #1123; a work line folded 61 pt short of it, #3005). Opened at the newest end it rises
        // to the top bar with what opens and what comes in after (#1173), the newest end on screen, and stays there while
        // a running turn's steps keep coming in under it (following on would scroll it away, holding back would freeze
        // the turn, #1046). Closed there while following, the list follows on. A fold the list could not keep the header
        // for glides to the newest end and follows from there (`ChatPin.landed`).
        let following = follow.follows
        var anchored = false, rise: CGFloat = 0
        if fromHeader {
            var next = follow
            let how = next.toggledRow(closing: wasOpen, atNewest: scratch.atNewest)
            anchored = how != .moment
            rise = how == .rising ? workRise(id) : 0
            pin.hold(id, from: id, slow: true, rise: rise, keep: anchored)
        }
        if wasOpen { scratch.foldedAt = .now; scratch.foldedAnchored = anchored }
        // Not taking the list: while the header settles nothing pulls it away (the pin has it) and nothing is held
        // back (the running turn opened at the newest keeps growing: it froze, #1046); then the chat goes on as before.
        holdFollow(anchored: anchored)
        if anchored, rise > 0, following, !run, !wasOpen { keepHeader(id, rise: rise) }
        var t = Transaction()
        t.disablesAnimations = true
        withTransaction(t) {
            if run {
                if openRuns.contains(id) { openRuns.remove(id) } else { openRuns.insert(id) }
            } else if openWork.contains(id) { openWork.remove(id) } else { openWork.insert(id) }
        }
        #if PERF_SIGNPOST
        PerfTrace.event("Work toggle", "open=\(!wasOpen) held=\(fromHeader)")
        #endif
    }

    /// How far up a work line opened at the newest end may go (`ChatPin.hold`'s `rise`): to the top of the list, under
    /// the header. Held where it was, its steps came in under the composer, out of sight: the first tap seemed to do
    /// nothing, and what arrived meanwhile was held back until the next tap folded it, when it all came in at once.
    /// Elsewhere it stays where it was tapped.
    func workRise(_ id: String) -> CGFloat {
        guard scratch.atNewest, let y = scratch.workHeadY[id], scratch.listFrame.height > 0 else { return 0 }
        return y - riseTop
    }

    /// How high on screen a row opened at the newest end goes (window y): just under the top bar (#1173, #3757).
    var riseTop: CGFloat { scratch.listFrame.minY + headerRoom + Theme.Space.l }

    #if DEBUG
    /// Where the work line header `id` is drawn (`DrawnProbe`); the Mac has no probe.
    static func drawnTop(_ id: String) -> CGFloat? {
        #if os(iOS)
        return DrawnProbe.top(id)
        #else
        return nil
        #endif
    }
    #endif

    /// A step of the work line `group` as it opens: steps appearing just after it opened fade in.
    func stepUnfolding(_ group: String) -> Unfolding {
        Unfolding(revealing: (revealUntil[group] ?? .distantPast) > .now)
    }

    /// A work line's header moved (its top on screen): kept for the fold probe, and told to the pin. The wake
    /// drawer draws its own lines ("dw-…") with this too; the chat's list has none of those, so the pin never moves it.
    func workHeadMoved(_ id: String, _ spot: ChatPin.Spot) {
        scratch.workHeadY[id] = spot.y
        pin.moved(id, to: spot)
    }

    /// Where a work line's header is, by its top: the open header is taller than the folded one, and held by its
    /// middle it pushed what is above it 10 pt up. The content is upside down: the top on screen is its far edge there.
    nonisolated static func headSpot(_ g: GeometryProxy) -> ChatPin.Spot {
        ChatPin.Spot(y: g.frame(in: .named(MessageMenu.area)).minY.rounded(), content: g.frame(in: .named(ChatPin.space)).maxY)
    }

    /// Whether the conversation on screen is a Persona Assistant conversation, whichever page opened it. The page's
    /// style alone is not the answer: a leader, supervisor or task conversation opened from the Agents page
    /// (`style == .dev`) is still a Persona conversation (`session.assistant`), so it keeps the pick and the remedy
    /// there too.
    var isAssistantConversation: Bool {
        AssistantModelChoice.isAssistantConversation(pageIsAssistant: style == .assistant,
                                                     isMain: key == model.assistantMain,
                                                     sessionAssistant: session?.assistant == true)
    }
    /// Every Persona conversation can keep its own model pick; its remedy and composer open this same sheet.
    var assistantModelPickAvailable: Bool {
        session?.unlisted != true && AssistantModelChoice.pickerAvailable(assistant: isAssistantConversation,
                                             keepsPick: model.keepsConversationModelPick(key.group))
    }
    var openAssistantModel: (() -> Void)? {
        guard assistantModelPickAvailable else { return nil }
        return { showAssistantModel = true }
    }

    /// Every Persona conversation's model-route remedy opens its own picker. The new turn-error code gates this remedy;
    /// the older saved-pick feature gates only the way back, not the choice of a working model.
    var openConversationModel: (() -> Void)? {
        guard isAssistantConversation, session?.unlisted != true else { return nil }
        return { showAssistantModel = true }
    }

    var conversationDefaultRule: AssistantModelChoice.DefaultRule {
        AssistantModelChoice.defaultRule(isMain: key == model.assistantMain,
                                         supervisor: model.isBackgroundSupervisor(key.sessionID),
                                         leader: model.assistantLeaders.contains(key.sessionID), origin: session?.origin)
    }

    /// Persona's last turn ended on a model set-up error the hub named (`turn_error_code`, docs/assistant/onboarding.md 4.4):
    /// the fix to show instead of Claude Code's 「Not logged in」 as an answer. Persona's conversations only, as the web;
    /// the page that opened the conversation does not decide this.
    func turnFix(raw: String? = nil, status: Int? = nil) -> TurnErrorFix? {
        guard isAssistantConversation, session?.unlisted != true else { return nil }
        if let fix = TurnErrorFix(code: session?.turnErrorCode, launcher: session?.launcher) { return fix }
        // A hub that did not code the turn still gets the web's narrow tool-search fallback; any coded kind wins.
        guard session?.turnErrorCode == nil, let raw else { return nil }
        return TurnErrorFix.toolSearch(raw: raw, status: status)
    }

    /// The Model Not Connected card for the line, when it is the turn's error: the last line, an answer or an API error.
    func turnErrorCard(_ line: ChatLine, raw: String?, status: Int? = nil) -> ReadinessCard? {
        guard let fix = turnFix(raw: raw, status: status), ChatLines.lastOfChat(currentLines())?.id == line.id else { return nil }
        let retry = fix.action == "retry" && !self.status.isActive && session?.canSend == true
        let canDrop = fix.action == "pick_model" && model.keepsConversationModelPick(key.group) && session?.modelPick != nil
        let followsDefault = AssistantModelChoice.followsDefault(isMain: key == model.assistantMain,
                                                                  supervisor: model.isBackgroundSupervisor(key.sessionID),
                                                                  leader: model.assistantLeaders.contains(key.sessionID), origin: session?.origin)
        return ReadinessCard(title: fix.title, detail: fix.detail, tone: .danger,
                             actionTitle: fix.action == "retry" ? (retry ? String(localized: "Retry") : nil) : String(localized: "Fix it"),
                             action: fix.action == "retry" && !retry ? nil : {
                                 switch fix.action {
                                 case "retry":
                                     guard let current = model.latest(key), !current.status.isActive, current.canSend else { return }
                                     model.sendNow(key, text: "继续") // i18n-ignore
                                 case "edit_provider": readinessRoute = .provider(session?.launcher)
                                 case "pick_model": openConversationModel?()
                                 case "connect_model":
                                     let launcher = session?.launcher?.trimmingCharacters(in: .whitespacesAndNewlines)
                                     if let launcher, !launcher.isEmpty {
                                         readinessRoute = .provider(launcher)
                                     } else {
                                         readinessRoute = .providerWizard
                                     }
                                 default: readinessRoute = .providerWizard
                                 }
                             },
                             altTitle: canDrop ? String(localized: followsDefault ? "Follow default" : "Undo pick") : nil,
                             alt: canDrop ? { Task { await model.dropConversationModel(key) } } : nil,
                             details: [raw].compactMap { $0 })
    }

    @ViewBuilder func lineView(_ line: ChatLine) -> some View {
        switch line.content {
        case .supervision(let id, _, let live, let source):
            if let activity = line.supervisionActivity {
                SupervisionActivityCard(activity: activity, parent: shownKey, pinKey: id,
                                        expanded: isSupervisionOpen(id)) {
                    toggleInPlace(pin, id, animation: Theme.Motion.state, closing: isSupervisionOpen(id)) { flipSupervision(id) }
                }
            } else {
                SupervisionRecordLine(live: live, open: isSupervisionOpen(id), source: source, summary: line.backgroundSummary) {
                    Haptics.tap()
                    toggleInPlace(pin, id, animation: Theme.Motion.state, closing: isSupervisionOpen(id)) { flipSupervision(id) }
                }
                .chatPinned(id)
            }
        case .backgroundGroup(let id, let members, let live, let summary):
            BackgroundFoldGroupRow(summary: summary.title, live: live, open: isSupervisionOpen(id)) {
                toggleBackgroundGroup(id, members: members)
            } onOpen: {
                loadBackgroundFolds(in: members)
            }
            .chatPinned(id)
        case .backgroundFold(let item):
            BackgroundFoldGroupRow(summary: BackgroundFoldSummary.make(members: [.serverFold(item)], live: false).title,
                                   live: false, open: isSupervisionOpen(line.id), identifier: "background-fold") {
                toggleBackgroundGroup(line.id, members: [.serverFold(item)])
            } onOpen: {
                loadBackgroundFolds(in: [.serverFold(item)])
            }
            .chatPinned(line.id)
        case .backgroundFoldStatus(_, let fold, let notice):
            BackgroundFoldStatusRow(notice: notice) {
                let key = shownKey
                Task { _ = await model.expandBackgroundFold(key, fold) }
            } expand: {
                guard case .more(let nextFrom) = notice else { return }
                let key = shownKey
                Task { _ = await model.expandBackgroundFold(key, fold, continueFrom: nextFrom) }
            }
        case .supervisionInput(let item):
            SupervisionInputLine(item: item)
        case .collaboration(let collaboration):
            CollaborationRoleLine(collaboration: collaboration, parent: shownKey, pinKey: line.id)
        case .row(let r):
            if let activity = line.supervisionActivity {
                SupervisionActivityMessage(activity: activity, parent: shownKey, pinKey: "source-" + line.id)
            } else if r.errorCandidate != nil, let card = turnErrorCard(line, raw: r.errorCandidate?.text) {
                card
            } else if minimalReplies, r.isAnswer {
                rowView(r, isLatest: false, live: true, replyModel: line.replyModel, showsPageShortcuts: line.pageOwnerID == nil)
                    .unfolding(Unfolding(revealing: scratch.revealingReply?.id == line.id
                                         && (scratch.revealingReply?.until ?? .distantPast) > .now))
            } else {
                #if os(iOS)
                if horizontalSizeClass == .regular, r.isAnswer, let answerID = r.answerItem?.id {
                    VStack(alignment: .leading, spacing: 0) {
                        rowView(r, isLatest: false, live: true, showsSource: line.showsSource, hidesPrompt: line.hidesPrompt,
                                compactSourceLabel: line.compactSourceLabel, replyModel: line.replyModel,
                                showsPageShortcuts: line.pageOwnerID == nil)
                        turnSourcesStrip(answerID)
                            .padding(.top, Theme.Space.xs)
                    }
                } else {
                    rowView(r, isLatest: false, live: true, showsSource: line.showsSource, hidesPrompt: line.hidesPrompt,
                            compactSourceLabel: line.compactSourceLabel, replyModel: line.replyModel,
                            showsPageShortcuts: line.pageOwnerID == nil)
                }
                #else
                rowView(r, isLatest: false, live: true, showsSource: line.showsSource, hidesPrompt: line.hidesPrompt,
                        compactSourceLabel: line.compactSourceLabel, replyModel: line.replyModel,
                        showsPageShortcuts: line.pageOwnerID == nil)
                #endif
            }
        case .answerPart(let item, let part, let index, let count):
            VStack(alignment: .leading, spacing: 0) {
                AssistantTextPart(item: item, part: part, index: index, count: count).equatable()
                    .chatMark(index == 0 ? "chat.answer." + item.id : "chat.answer.\(item.id).\(index)")
                if index == count - 1 {
                    #if os(iOS)
                    if horizontalSizeClass == .regular {
                        turnSourcesStrip(item.id)
                    }
                    #endif
                    if let replyModel = line.replyModel { ReplyModelLabel(model: replyModel, itemID: item.id).equatable() }
                    ReplyUsageFooter(item: item)
                }
            }
        case .feed(let item): FeedLine(item: item, group: shownKey.group)
        case .quick(let result): QuickResultCard(result: result)
        case .placeMap(let result): PlaceMapCard(result: result)
        case .day(let date): DayLine(date: date)
        case .modeChange(_, let change): ModeChangeLine(change: change, session: session)
        case .modelChange(_, let from, let to):
            if let names = line.modelNames { ModelChangeDivider(names: names, rawFrom: from, rawTo: to, reason: line.refusalReason) }
        #if canImport(PersonaAgentSwitch)
        case .engineSwitch(_, let handoff, let item, let sourceSessionID):
            EngineSwitchDividerView(
                handoff: handoff,
                item: item,
                sourceKey: SessionKey(group: shownKey.group, machineID: shownKey.machineID, sessionID: sourceSessionID),
                manager: session?.manager ?? model.assistantItemManagers[shownKey] ?? model.namedMachine(shownKey.machineRef)?.manager,
                allowsActions: session.map { !$0.hasSource || $0.canSend } == true
            ).equatable()
        case .engineHistoryNotice(_, let kind):
            EngineHistoryNoticeRow(kind: kind) {
                if case .failed(let sid, _, _) = kind {
                    Task { await engineHistory.retry(sessionID: sid, machineRef: shownKey.machineRef, api: model.api(shownKey.group)) }
                }
            }
        #endif
        case .apiError(let item, let info, let count):
            if let card = turnErrorCard(line, raw: info.raw, status: info.status) {
                card
            } else {
            // Retry only when the error is the last thing, the agent is not working (someone may have retried already) and
            // trying again can help (not a login or a bad request). An exhausted model recovery chain that can send
            // qualifies too (#7824): Retry runs the request again, on the configured model once it is back, even after a
            // refusal the error text alone calls final.
            // Not when the fallback model is missing (#4489): Continue would go to the same model.
            // The exhausted chain's words go on the last error only; an earlier error in the chat is not what they explain.
            APIErrorCard(info: info, count: count, at: item.ts,
                         recovery: ModelFallbackText.exhaustedRecovery(session).flatMap { r in ChatLines.lastOfChat(currentLines())?.id == line.id ? r : nil },
                         retry: ModelFallbackText.offersRetry(transient: info.transient, session: session)
                             && !status.isActive && ChatLines.lastOfChat(currentLines())?.id == line.id
                             && model.session(key)?.turnErrorCode != ModelFallbackText.unavailableCode
                             ? { model.sendNow(key, text: "继续") } : nil) // i18n-ignore
            }
        case .userImages(_, let items):
            // Close to the bubble below it, like the photos on a message being sent (the list's spacing is 14).
            SentPhotos(images: items.compactMap(\.image)).padding(.bottom, -8)
        case .work(let id, let items, let live, let start, let end):
            VStack(alignment: .leading, spacing: 0) {
                WorkLine(items: items, live: live, start: start, end: end, open: isOpen(id, live: live), agents: live ? agentsWorking : nil,
                         compaction: live ? model.liveCompaction(key) : nil,
                         retryLabel: live ? assistantRetryLabel : nil,
                         accepting: live && items.isEmpty && sendPhase == .processing && !status.isActive,
                         minimal: minimalReplies, hasRecords: !line.processRecords.isEmpty,
                         openTerminal: live && style == .dev && session?.canTerminal == true ? { openTerminal() } : nil) {
                    toggleWork(id, fromHeader: true)
                }
                .equatable()
                if !live, let replyModel = line.replyModel {
                    ReplyModelLabel(model: replyModel, itemID: nil).equatable()
                }
            }
            .modifier(WorkHeadReport(id: id, moved: workHeadMoved))
        case .workStep(let group, let item, let first):
            Group {
                if let collaboration = line.collaborationTrace {
                    CollaborationTraceRow(collaboration: collaboration, parent: shownKey, first: first)
                } else {
                    WorkStepView(item: item, first: first, plan: line.plan).equatable()
                }
            }
            .unfolding(stepUnfolding(group))
        case .agentOut(_, let call):
            // A card of its own (no rail on the timeline: the line above is shut).
            Group {
                if WorkflowCallCard.isWorkflow(call) { WorkflowCallCard(call: call) } else { SubagentCard(call: call) }
            }
            .background { if !WorkCardSlice.timeline { WorkCardSlice(top: true, bottom: true) } }
        case .agents(let group, let calls, let first, let alone):
            SubagentGrid(calls: calls, first: first, alone: alone)
                .unfolding(alone ? Unfolding() : stepUnfolding(group))
        case .toolRun(let id, let calls, let open, let first):
            ToolRunRow(calls: calls, open: open, first: first) { toggleRun(id) }
                .equatable()
                .unfolding(stepUnfolding(id.components(separatedBy: "/run-")[0])) // a run's id is "<work line>/run-<first call>"
                .modifier(WorkHeadReport(id: id, moved: workHeadMoved))
        case .workEnd(let group, let count, let files):
            if StyleSpec.current.components == .beautiful && !(count == 0 && line.processParentID != nil) {
                // The foot of the open work line's card: the files it changed, then Collapse.
                WorkEndView(count: count, files: files, pinKey: "work-end-" + group) { toggleWork(group, fromHeader: false) }
                    .equatable()
                    .unfolding(stepUnfolding(group))
            } else {
                // The foot of the open work line's card.
                Button { toggleWork(group, fromHeader: false) } label: {
                    HStack(spacing: Theme.Space.sm) {
                        ThemedIcon(Theme.Icon.collapse).font(Theme.Font.labelStrong)
                        if count == 0 && line.processParentID != nil {
                            Text("Collapse steps").lineLimit(1)
                        } else {
                            Text("Collapse \(count) steps [Chat View 608bfc]").lineLimit(1).fixedSize()
                        }
                    }
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .padding(.leading, WorkCardSlice.contentLeading(typeSize))
                    .padding(.trailing, WorkCardSlice.inset)
                    .padding(.vertical, Theme.Space.m)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background { WorkCardSlice(top: false, bottom: true) }
                    .overlay(alignment: .top) { WorkCardSlice.separator }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Collapse steps")
                .accessibilityIdentifier("work-fold-bottom")
                .unfolding(stepUnfolding(group))
            }
        case .recaps(_, let items):
            RecapCard(items: items).chatPinned("recap-" + line.id) // where the open recap folds to (`dismissRecap`)
        case .viewed(_, let images):
            ViewedImagesRow(images: images).equatable()
        case .turnChanges(let id, let changes):
            TurnChangesCard(pinKey: id, changes: changes, canReview: canReviewTurnChanges).equatable()
        case .toolViews(_, let views):
            ToolViewAttachmentsRow(views: views, link: $link).equatable()
        }
    }

    #if os(iOS)
    nonisolated struct EarlierFeedRead: Hashable, Sendable {
        var showing: Bool
        var generation: Int
        var retry: Int
    }

    nonisolated struct DirectionMessageLink: Identifiable, Sendable {
        let id: String
        let rows: [ChatRow]
    }

    func loadEarlierDirectionFeed() async {
        guard let api = model.api(key.group)?.manager(feedManager) else { return }
        if let current = TasksStore.shared.load(key.sessionID, refreshTodos: false, api: api) { await current.value }
        guard !Task.isCancelled else { return }
        do {
            try await TasksStore.shared.loadEarlierFeed(key.sessionID, api: api)
            if !Task.isCancelled { earlierFeedFailed = false }
        } catch {
            if !Task.isCancelled { earlierFeedFailed = true }
        }
    }

    func openDirectionMessageLink(_ item: String) async {
        let key = shownKey
        defer {
            if directionLinkRequest == item { directionLinkRequest = nil; entry = nil }
        }
        guard let history = store.history, let api = model.api(key.group) else { return }
        do {
            let items = try await api.linkedItems(key, itemID: item, history: history)
            let rows = await Task.detached(priority: .userInitiated) {
                ChatStore.buildRows(ChatStore.withImageRefs(items, key))
            }.value
            guard !Task.isCancelled, shownKey == key, store.history == history,
                  directionLinkRequest == item, api.sameSettingsScope(as: model.api(key.group)) else { return }
            directionLink = DirectionMessageLink(id: item, rows: rows)
        } catch {
            if !Task.isCancelled { model.show(error) }
        }
    }

    func linkedDirectionMessage(_ link: DirectionMessageLink) -> some View {
        NavigationStack {
            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: Theme.Space.l) {
                        ForEach(link.rows, id: \.id) { row in
                            rowView(row, isLatest: false, live: false).id(row.id)
                        }
                    }
                    .padding(Theme.Space.page)
                }
                .task {
                    await Task.yield()
                    proxy.scrollTo(link.id, anchor: .center)
                }
            }
            .navigationTitle("Linked Message")
            .toolbar { SheetClose { directionLink = nil } }
        }
        .accessibilityIdentifier("direction.history.link")
    }
    #endif

    static let bottomID = "chat-bottom"

    /// Scrolls to the sentinel after the last row by id: SwiftUI lays that row out and positions around it, unlike
    /// `scrollTo(edge: .bottom)`, which trusts the lazy stack's estimated height and can land in unrendered space.
    /// Lands on the entry target once its line exists (the cache or the first page may not hold it yet).
    func landEntry(_ lines: [ChatLine]) {
        guard scratch.presentationActive, let target = entry, !lines.isEmpty || (store.clearFloorSeq != nil && store.backlogBuilt) else { return }
        var id: String?
        switch target {
        case .latestAnswer:
            // The line right after the last input: the start of what the agent did and said for it.
            if let i = lines.lastIndex(where: \.isInput), i + 1 < lines.count { id = lines[i + 1].id }
        case .message(let item):
            // A hub link's or a search result's message (#6284): brought to the middle and lit up as a quote's is, a
            // little longer, as the chat has just opened (`landingHold`); further up than what is loaded, older pages
            // the same way as for a saved place; not found, the chat stays at the newest.
            if jumpToMessage(item, hold: Theme.Quote.landingHold, opening: questionReadOpening) {
                entry = nil
            } else if store.backlogBuilt {
                #if os(iOS)
                if store.clearFloorSeq != nil {
                    directionLinkRequest = item
                    return
                }
                #endif
                if store.hasMore, scratch.entryPages < Self.entryPageLimit {
                    searchOlderForEntry()
                } else {
                    _ = jumpToQuoted(ContextRef(kind: "quote", title: "", url: "", text: "", msg: item), hold: Theme.Quote.landingHold)
                    entry = nil
                }
            }
            return
        case .card(let card):
            // A task's card opened from the assistant's pager (#12625): the message it is about, then as a link's message.
            // Not in what is loaded: older pages as for a link; none at all, the chat stays at its newest.
            guard store.backlogBuilt else { return }
            if let item = CardSource.source(for: card, in: store.items) {
                entry = .message(item)
                landEntry(lines)
            } else if !(card.toolUseID ?? "").isEmpty, store.hasMore, scratch.entryPages < Self.entryPageLimit {
                searchOlderForEntry() // a card without an id takes the newest question loaded, never an older page's
            } else {
                entry = nil
            }
            return
        #if os(iOS)
        case .starred(let jump):
            guard checkedStar == jump.id, shownKey == jump.key, let source = jump.starred else { return }
            if let item = store.items.first(where: { $0.id == source.item }) {
                guard source.matches(item) else {
                    entry = nil
                    model.toast = Toast(String(localized: "The original message is unavailable."))
                    return
                }
                if jumpToMessage(source.item, hold: Theme.Quote.landingHold, opening: questionReadOpening, stillMatches: {
                    shownKey == jump.key && store.items.contains(where: source.matches)
                }) { entry = nil; return }
            }
            if store.backlogBuilt {
                if store.clearFloorSeq != nil {
                    directionLinkRequest = source.item
                    return
                }
                if store.hasMore, scratch.entryPages < Self.entryPageLimit {
                    searchOlderForEntry()
                } else {
                    entry = nil
                    model.toast = Toast(String(localized: "Couldn't find the original message in the loaded chat."))
                }
            }
            return
        #endif
        case .line(let saved):
            if let anchor = ChatLines.readingAnchor(saved, in: lines) {
                id = anchor
            } else if store.backlogBuilt {
                // Further up than what is loaded: a cold start has the last two turns (the cache, the hub's first
                // page). Older pages until it shows, a few at most (#597); judged only on built lines, the page merges
                // before they are. Not found: stay at the newest. Left waiting, it used to yank the list there (and
                // stop following) whenever paging up later happened to load that line.
                if store.hasMore, scratch.entryPages < Self.entryPageLimit {
                    searchOlderForEntry()
                } else {
                    entry = nil
                }
                return
            }
        }
        guard let id else { return }
        entry = nil
        setFollow { $0.land() }
        if target == .latestAnswer, let i = lines.lastIndex(where: \.isInput) {
            landUnderInput(lines[i].id)
            return
        }
        scratch.landingSpan = nil
        pin.touched = false
        land(on: id) {
            // Flipped: anchoring at the scroll view's bottom is the top of the screen — the line starts the page.
            #if DEBUG || PERF_SIGNPOST
            ChatBaseline.count("entryWrite")
            #endif
            position.scrollTo(id: id, anchor: .bottomLeading)
            try await Task.sleep(for: .milliseconds(300))
            #if DEBUG || PERF_SIGNPOST
            ChatBaseline.count("entryWrite")
            #endif
            position.scrollTo(id: id, anchor: .bottomLeading)
            try await Task.sleep(for: .milliseconds(100))
            landed()
            try await keepLandingForFiles(\.lowerBound)
            try await mendBlankLanding(on: id)
        }
    }

    /// The saved place's search (`landEntry`): turns per older page, and pages at most.
    static let entryPageTurns = 10
    static let entryPageLimit = 10

    /// One older page for the saved place, then the look again once its lines are built. A page that fails or brings
    /// nothing ends the search (stay at the newest), as does leaving for another chat; each wait gives up after 10 s.
    func searchOlderForEntry() {
        guard !scratch.entrySearching else { return }
        scratch.entrySearching = true
        scratch.entryPages += 1
        let store = store, key = shownKey, generation = jumpRun.generation
        Task { @MainActor in
            defer { scratch.entrySearching = false }
            let deadline = ContinuousClock.now + .seconds(10)
            while store.isLoadingOlder, ContinuousClock.now < deadline { try? await Task.sleep(for: .milliseconds(50)) }
            let before = store.items.count
            let loaded = await model.loadOlder(key, turns: Self.entryPageTurns)
            guard generation == jumpRun.generation, shownKey == key, entry != nil else { return } // another chat, or the user took the list
            guard loaded, store.items.count > before else { entry = nil; return }
            while store.isRebuilding, ContinuousClock.now < deadline + .seconds(10) { try? await Task.sleep(for: .milliseconds(20)) }
            guard generation == jumpRun.generation else { return }
            scratch.entrySearching = false
            landEntry(currentLines())
        }
    }

    func land(on measuredLine: String? = nil, _ action: @escaping @MainActor () async throws -> Void) {
        guard scratch.presentationActive else { return }
        if landing != measuredLine { landing = measuredLine }
        jumpRun.land(action)
    }

    func invalidateScrollWork() {
        jumpRun.cancel()
        if landing != nil { landing = nil }
        if follow.mode == .landing { setFollow { $0.landed() } }
    }

    /// A landing is over: near the newest end it follows (a line in the last screenful lands there: what arrived after
    /// it was held back with no ↓, TestFlight 50/51), further up it reads (#597), by the geometry.
    func landed() {
        setFollow { $0.landed() }
        mendMisplacedStartSoon()
        mendMissingRowSoon()
    }

    /// The end sentinel (`bottomID`), the lazy stack's first row, was laid out `y` from the stack's top: 0 when the stack
    /// placed its rows from its start.
    func startPlaced(at y: CGFloat) {
        guard abs(scratch.startY - y) > 0.5 else { return }
        scratch.startY = y
        mendMisplacedStartSoon()
    }

    /// The newest line was laid out with vertical span `span` in `ChatPin.space`.
    func newestPlaced(_ span: ChatRowSpan) {
        if let last = scratch.newestLineSpan, last.id == span.id,
           abs(last.minY - span.minY) <= 0.5, abs(last.maxY - span.maxY) <= 0.5 { return }
        scratch.newestLineSpan = span
        mendMisplacedStartSoon()
    }

    /// The pending/undelivered row sitting directly before the newest line was laid out with `span` in `ChatPin.space`.
    func beforeNewestPlaced(_ span: ChatRowSpan) {
        if let last = scratch.beforeNewestSpan, last.id == span.id,
           abs(last.minY - span.minY) <= 0.5, abs(last.maxY - span.maxY) <= 0.5 { return }
        scratch.beforeNewestSpan = span
        mendMisplacedStartSoon()
    }

    /// Nothing is drawn between the end sentinel (`bottomID`) and the first row of `stackRows`: no rewound-tail banner,
    /// voice captions, error label, live streamed text, or typing indicator.
    var nothingBeforeStackRows: Bool {
        (editBranches.viewingHistory || branchProjection.tailDisclosure == nil || store.tailBranches.isEmpty)
            && !(viewing == nil && !editBranches.viewingHistory && (model.voice?.isBound(to: key) ?? false))
            && (store.error == nil || store.shouldShowItemsLoadError)
            && (editBranches.viewingHistory || !hasLiveTail)
            && (editBranches.viewingHistory || frozen != nil || (sendPhase == nil && !startingTurn(shownPending)))
    }

    /// Nothing is drawn between the end sentinel and the newest line (`chatRows`): no streamed words, typing line,
    /// bottom-anchored unsent message, error or call captions.
    var newestAlone: Bool {
        if !scratch.stackRows.isEmpty {
            return ChatLines.isNewestAlone(
                in: scratch.stackRows,
                newestLineID: scratch.lines.last?.id,
                nothingBeforeStackRows: nothingBeforeStackRows
            )
        }
        return shownPending.isEmpty && (editBranches.viewingHistory || keptUndelivered.isEmpty) && nothingBeforeStackRows
    }

    /// The stack placed its newest end by estimate (#7382) or mislaid the pending/newest boundary (#22618): the sentinel
    /// off the stack's top, the newest line overlapping the sentinel or its preceding pending bubble, a blank gap past
    /// them, or a drawn newest line collapsed to <= 1 pt.
    var startMisplaced: Bool {
        let newestID = scratch.lines.last?.id
        let newestExpected = scratch.lines.last.map { ChatStackRow.line($0).expectsVisibleBox(assistantStyle: style == .assistant) } ?? false
        let newestDrawn = newestID.map { scratch.drawnLines.contains($0) } ?? false
        let beforeID = scratch.beforeNewestID
        let beforeIsFirst = beforeID != nil && nothingBeforeStackRows && scratch.stackRows.first?.id == beforeID
        return ChatLines.isStartMisplaced(
            startY: scratch.startY,
            newestLine: scratch.newestLineSpan,
            newestLineID: newestID,
            beforeNewest: scratch.beforeNewestSpan,
            beforeNewestID: beforeID,
            beforeNewestIsFirst: beforeIsFirst,
            newestAlone: newestAlone,
            newestDrawn: newestDrawn,
            newestExpectedVisible: newestExpected,
            spacing: layout.rowSpacing,
            slack: Self.startSlack
        )
    }

    /// Expected-visible row missing from `scratch.drawnLines` while rows on both sides of it are drawn (an unmaterialized
    /// interior hole in the flipped `LazyVStack`), or the newest line absent above a drawn pending bubble despite ample
    /// open viewport space above it (#22618).
    func missingVisibleRowID() -> String? {
        let rows = scratch.stackRows
        guard !rows.isEmpty else { return nil }
        var drawn = Set(scratch.drawnLines)
        #if DEBUG
        if Self.simulateMissingRow, scratch.missingRowMends == 0,
           !shownPending.isEmpty,
           (pin.measuredNewestGap ?? scratch.newestGap) > 80,
           let newestID = scratch.lines.last?.id,
           drawn.contains(newestID) {
            drawn.remove(newestID)
        }
        #endif
        let assistant = style == .assistant
        if let hole = ChatLines.missingVisibleRowID(in: rows, drawn: drawn, assistantStyle: assistant) {
            return hole
        }
        if let beforeID = scratch.beforeNewestID,
           let before = scratch.beforeNewestSpan, before.id == beforeID {
            let gap = max(0, pin.measuredNewestGap ?? scratch.newestGap)
            let visibleHeight = max(0, scratch.listFrame.height - Self.endRoom - headerRoom - 10)
            let knownNextHeight = scratch.newestLineSpan.flatMap { $0.id == scratch.lines.last?.id ? $0.height : nil }
            if let blank = ChatLines.blankRowAboveAnchorID(
                in: rows,
                drawn: drawn,
                anchorID: beforeID,
                anchorMaxY: before.maxY,
                visibleMaxY: gap + visibleHeight,
                spacing: layout.rowSpacing,
                knownNextHeight: knownNextHeight,
                assistantStyle: assistant
            ) {
                return blank
            }
        }
        return nil
    }

    /// How far off the newest end may be placed before the list is built again (rounding, a pixel).
    static let startSlack: CGFloat = 1

    /// `mendMisplacedStart` a moment later, if the stack still has it so then: rows coming in or going out at the newest
    /// end are placed over a few frames.
    func mendMisplacedStartSoon() {
        guard scratch.presentationActive, startMisplaced else { return }
        scratch.startMendTask?.cancel()
        let generation = jumpRun.generation
        scratch.startMendTask = Task { @MainActor in
            try? await Task.sleep(for: .milliseconds(300))
            guard !Task.isCancelled, generation == jumpRun.generation else { return }
            mendMisplacedStart()
        }
    }

    /// `mendMissingRow` a moment later if an interior row or the newest reply above a pending bubble stays missing from
    /// `drawnLines` once the list comes to rest (#22618).
    func mendMissingRowSoon() {
        guard scratch.presentationActive else { return }
        guard missingVisibleRowID() != nil else {
            scratch.missingRowTask?.cancel()
            scratch.missingRowTask = nil
            return
        }
        scratch.missingRowTask?.cancel()
        let generation = jumpRun.generation
        scratch.missingRowTask = Task { @MainActor in
            try? await Task.sleep(for: .milliseconds(200))
            guard !Task.isCancelled, generation == jumpRun.generation else { return }
            mendMissingRow()
        }
    }

    /// The lazy stack placed its newest rows away from where its content starts (#7382, #1942, #22618). After a landing
    /// far from the newest end or after queuing an offline bubble above a long reply, SwiftUI can leave rows placed by
    /// estimated heights, never corrected: rows taller than estimated overlap the sentinel or pending bubble, while shorter
    /// estimates leave blank room. Done once the newest line (or its preceding pending bubble) is on screen and nothing
    /// moves the list: not under a finger, in a glide, a jump, a landing or a held row; otherwise the next time the list
    /// comes to rest. Logged (category `chat-landing`) with numbers only.
    func mendMisplacedStart() {
        guard startMisplaced, !scratch.userDragging, entry == nil, landing == nil, !pin.holding,
              let newest = scratch.lines.last else { return }
        let newestOrPendingDrawn = scratch.drawnLines.contains(newest.id)
            || (scratch.beforeNewestID.map { scratch.drawnLines.contains($0) } ?? false)
        guard newestOrPendingDrawn else { return }
        if let list = pin.list, list.isTracking || list.isDecelerating || jumpRun.running { return }
        // A list that keeps reporting a misplaced start is left alone after one try a second: never a loop of builds.
        guard Date.now.timeIntervalSince(scratch.startMendedAt) > 1, spendListMend() else { return }
        scratch.startMendedAt = .now
        let start = Int(scratch.startY), placed = Int(scratch.newestLineSpan?.minY ?? 0)
        #if DEBUG
        scratch.startMends += 1
        #endif
        let savedGap = max(0, pin.measuredNewestGap ?? scratch.newestGap)
        let viewportHeight = max(pin.list?.bounds.height ?? 0, scratch.listFrame.height)
        let stackRowIDs = scratch.stackRows.map(\.id)
        var anchorID = ChatLines.misplacedStartAnchorID(
            savedGap: savedGap,
            viewportHeight: viewportHeight,
            stackRowIDs: stackRowIDs,
            visibleLines: scratch.visibleLines,
            drawnLines: scratch.drawnLines,
            newestID: newest.id
        )
        if savedGap > ChatListRebuildRestore.snapTolerance, anchorID == newest.id,
           let readingAnchor = ChatLines.visibleReadingAnchorID(
               stackRowIDs: stackRowIDs,
               visibleLines: scratch.visibleLines,
               drawnLines: scratch.drawnLines,
               newestID: newest.id
           ) {
            anchorID = readingAnchor
        }
        rebuildListPreservingPosition(
            anchorID: anchorID,
            reason: "misplaced newest end: sentinel at \(start), newest line at \(placed) pt"
        )
    }

    /// Rebuilds the flipped lazy stack when SwiftUI leaves an expected-visible row unmaterialized in the middle of the
    /// viewport (or leaves blank space above a drawn pending bubble), restoring the user's scrolled reading spot (#22618).
    func mendMissingRow() {
        guard !scratch.userDragging, entry == nil, landing == nil, !pin.holding,
              let missingID = missingVisibleRowID() else { return }
        if let list = pin.list, list.isTracking || list.isDecelerating || jumpRun.running { return }
        guard Date.now.timeIntervalSince(scratch.startMendedAt) > 1, spendListMend() else { return }
        scratch.startMendedAt = .now
        let drawnCount = scratch.drawnLines.count
        let rowCount = scratch.stackRows.count
        #if DEBUG
        scratch.missingRowMends += 1
        #endif
        rebuildListPreservingPosition(
            anchorID: missingID,
            reason: "missing visible row in flipped stack (drawn \(drawnCount)/\(rowCount))"
        )
    }

    /// One of the builds these rows have left (`ListMendBudget`): the two mends above share them.
    func spendListMend() -> Bool {
        scratch.mendBudget.spend(.init(conversation: shownKey, width: Int(scratch.listFrame.width.rounded()),
                                       rows: scratch.stackRows.map(\.id)))
    }

    /// Rebuilds the flipped `LazyVStack` (`listBuild += 1`) to clear corrupted lazy layout/eviction state, then restores
    /// the user's reading position on the newly attached `UIScrollView` (or returns to the newest end when already there).
    func rebuildListPreservingPosition(anchorID: String?, reason: String) {
        let key = shownKey
        let oldList = pin.list
        let savedGap = max(0, pin.measuredNewestGap ?? scratch.newestGap)
        let wasFollowing = follow.follows
        let viewportHeight = max(oldList?.bounds.height ?? 0, scratch.listFrame.height)
        let restore = ChatListRebuildRestore.plan(
            savedGap: savedGap,
            wasFollowing: wasFollowing,
            viewportHeight: viewportHeight,
            anchorID: anchorID
        )
        scratch.startY = 0
        scratch.newestLineSpan = nil
        scratch.beforeNewestSpan = nil
        scratch.drawnLines = []
        Self.landingLog.notice("\(reason, privacy: .public); built again (gap \(Int(savedGap.rounded()), privacy: .public) pt)")
        switch restore {
        case .snapToNewest:
            listBuild += 1
            setFollow { $0.follow() }
            position.scrollTo(edge: .top)
            return
        case .directOffset, .anchorRow:
            // Forget any retained `.top` edge before recreating the ScrollView so the new UIScrollView is not pinned
            // to the newest end while the scrolled reading offset is restored.
            position = ScrollPosition(idType: String.self)
            listBuild += 1
        }
        land {
            for _ in 0..<10 {
                try await Task.sleep(for: .milliseconds(30))
                guard scratch.presentationActive, shownKey == key, !scratch.userDragging, entry == nil, landing == nil else { return }
                if let newList = pin.list, newList !== oldList {
                    switch restore {
                    case .snapToNewest:
                        return
                    case .directOffset(let gap, let fallbackAnchorID):
                        // Wait for the rebuilt flipped LazyVStack to lay out enough content height to hold `gap`
                        // rather than clamping immediately to `oldest == newest` (the bottom).
                        for _ in 0..<10 {
                            try await Task.sleep(for: .milliseconds(30))
                            guard scratch.presentationActive, shownKey == key, pin.list === newList, !scratch.userDragging,
                                  !newList.isTracking, !newList.isDecelerating else { return }
                            if let target = ChatListRebuildRestore.directTarget(
                                newest: ChatJumpRun.newest(newList),
                                oldest: ChatJumpRun.oldest(newList),
                                savedGap: gap
                            ) {
                                newList.setContentOffset(CGPoint(x: newList.contentOffset.x, y: target), animated: false)
                                reconcileNewestGeometry()
                                return
                            }
                        }
                        if let fallbackAnchorID {
                            setFollow { $0.read() }
                            position.scrollTo(id: fallbackAnchorID, anchor: .center)
                        } else if let target = ChatListRebuildRestore.fallbackDirectTarget(
                            newest: ChatJumpRun.newest(newList),
                            oldest: ChatJumpRun.oldest(newList),
                            savedGap: gap
                        ) {
                            newList.setContentOffset(CGPoint(x: newList.contentOffset.x, y: target), animated: false)
                            reconcileNewestGeometry()
                        }
                    case .anchorRow(let id):
                        try await Task.sleep(for: .milliseconds(30))
                        guard scratch.presentationActive, shownKey == key, pin.list === newList, !scratch.userDragging,
                              !newList.isTracking, !newList.isDecelerating else { return }
                        setFollow { $0.read() }
                        position.scrollTo(id: id, anchor: .center)
                    }
                    return
                }
            }
            if scratch.presentationActive, let anchorID, shownKey == key, !scratch.userDragging {
                setFollow { $0.read() }
                position.scrollTo(id: anchorID, anchor: .center)
            }
        }
    }

    /// Opened again at the place it was left, a chat on a phone showed only its header, ↓ and the composer, no line
    /// drawn anywhere, until it was closed (#1386; never on a simulator). A landing that leaves no line in the viewport
    /// builds the list again and lands once more; still nothing, it goes to the newest. Each step writes one line to the
    /// system log (category `chat-landing`) with counts and geometry only, never ids or text.
    func mendBlankLanding(on id: String) async throws {
        let key = shownKey
        var pretend = false
        #if DEBUG
        pretend = Self.blankLanding
        if pretend, let list = pin.list { list.contentOffset.y = list.contentSize.height + 2 * list.bounds.height }
        #endif
        for attempt in 1...2 {
            try await Task.sleep(for: .milliseconds(150))
            guard scratch.presentationActive else { return }
            let lines = scratch.lines
            let blank = scratch.drawnLines.isEmpty || pretend
            pretend = false
            guard shownKey == key, !lines.isEmpty, blank, !scratch.userDragging, entry == nil else {
                if attempt > 1 { logLanding("mended", attempt: attempt - 1, on: id, lines: lines) }
                return
            }
            logLanding("blank", attempt: attempt, on: id, lines: lines)
            #if DEBUG
            scratch.blankLandings += 1
            #endif
            listBuild += 1
            try await Task.sleep(for: .milliseconds(50))
            guard scratch.presentationActive else { return }
            if attempt == 1, lines.contains(where: { $0.id == id }) {
                setFollow { $0.land() }
                position.scrollTo(id: id, anchor: .bottomLeading)
                try await Task.sleep(for: .milliseconds(300))
                if scratch.presentationActive { position.scrollTo(id: id, anchor: .bottomLeading) }
                landed()
            } else {
                setFollow { $0.follow() }
                position.scrollTo(edge: .top)
            }
        }
        try await Task.sleep(for: .milliseconds(150))
        guard scratch.presentationActive, shownKey == key else { return }
        logLanding(scratch.drawnLines.isEmpty ? "still blank" : "mended", attempt: 2, on: id, lines: scratch.lines)
    }

    static let landingLog = Logger(subsystem: "persona", category: "chat-landing")

    /// One line about a landing: where the target is among the lines, what is drawn, where the list is.
    func logLanding(_ what: String, attempt: Int, on id: String, lines: [ChatLine]) {
        let at = lines.firstIndex(where: { $0.id == id }) ?? -1
        let list = pin.list
        let offset = list.map { Int($0.contentOffset.y) } ?? -1
        let content = list.map { Int($0.contentSize.height) } ?? -1
        let height = list.map { Int($0.bounds.height) } ?? -1
        Self.landingLog.notice("""
            \(what, privacy: .public) after landing (try \(attempt, privacy: .public)): line \(at, privacy: .public) of \(lines.count, privacy: .public), \
            drawn \(scratch.drawnLines.count, privacy: .public), visible \(scratch.visibleLines.count, privacy: .public), \
            offset \(offset, privacy: .public), content \(content, privacy: .public), height \(height, privacy: .public), \
            mode \(String(describing: follow.mode), privacy: .public), build \(listBuild, privacy: .public)
            """)
    }

    /// New content arrived: following goes to the newest, unless a tapped header is held in place (`ChatPin`). Nothing
    /// here turns following on; that is `ChatFollow`'s (it used to, at the newest end untouched, to make up for the
    /// sentinel and following disagreeing: #754).
    func contentArrived(foldChrome: Bool) {
        // A finger on the list: not even at the newest end. The scroll phase says `tracking` only once the finger has
        // moved; touched down near the newest, the chat jumped there under it (`ScrollUnderPushTests`, 263 pt).
        if pin.list?.isTracking == true { return }
        guard follow.follows, !pin.holding else { return }
        // ↓ is on its way to the newest end: it gets there whatever arrives meanwhile (the flipped list's newest end is
        // offset 0 however much comes in), and a jump of this one's would cut its glide short. It looks again once there.
        if jumpRun.running { return }
        // More than a screen away while following: a work line opened at the newest end of a running turn, its steps
        // between the header and the newest. Its next step glides there rather than jumping a screen or more.
        scrollToEnd(animated: scratch.listFrame.height > 0 && scratch.newestGap > scratch.listFrame.height)
        if foldChrome, userScrolled { hideChrome() }
    }

    /// How much of your last message stays on screen above the answer: about its last line (and the bubble's edge).
    static let inputTail: CGFloat = 34

    /// A finished turn you have not seen: your message's last line at the top of the page, the agent's answer under it.
    /// Jumps to the message, then moves by what is measured (rows not drawn yet only have estimated heights). The
    /// header folds to its slim bar at once (you came to read; it would fold a moment later anyway and uncover more of
    /// your message), so the page is laid out against the slim bar.
    func landUnderInput(_ input: String) {
        scratch.landingSpan = nil
        pin.touched = false
        land(on: input) {
            position.scrollTo(id: input, anchor: .bottomLeading)
            for n in 0..<8 {
                try await Task.sleep(for: .milliseconds(60))
                if n == 1 { hideChrome() } // once the header has measured itself
                guard let bottom = scratch.landingSpan?.upperBound, scratch.listFrame.height > 0 else { continue }
                let want = scratch.listFrame.minY + (style == .dev ? (sideBars ? sideHeaderHeight : chrome.settledHeight) : AssistantTopBar.room(railEdge) + topExtra) + Self.inputTail
                let off = want - bottom // > 0: too high; the flipped list scrolls toward older to lower it
                if abs(off) < 1 { break }
                scrollList(to: chrome.offset + off)
            }
            landed()
            try await keepLandingForFiles(\.upperBound)
            try await mendBlankLanding(on: input)
        }
    }

    /// The landing's last step. Files named on the first screen turn into their names as the computer answers, usually within a
    /// moment: they wait until the list is where it lands (`FilePresence.settled`), and are put in from here on, the `edge` of
    /// the line landed on put back in the same pass as each is laid out (`ChatScratch.landingSpan`), so that nothing moves
    /// (#40074). An answer that takes longer, or comes after a finger touched the list, waits for the newest end.
    func keepLandingForFiles(_ edge: KeyPath<ClosedRange<CGFloat>, CGFloat>) async throws {
        defer {
            scratch.landingKeeps = nil
            if !Task.isCancelled { // else what took the list has its own landing, or none
                landing = nil
                mendMisplacedStartSoon()
                mendMissingRowSoon()
            }
        }
        let files = FileScope(machine: key.machineRef, cwd: session?.cwd ?? "")
        // At the newest end the list keeps its place by itself.
        guard !pin.touched, pin.readsHistory, let at = scratch.landingSpan?[keyPath: edge],
              pin.waits || model.filePresence.asking(in: files) else { return }
        // From here on only this moves the list: holding the row's id, SwiftUI put it back too, a frame later, and the page stood
        // twice as far off.
        position = ScrollPosition(idType: String.self)
        scratch.landingKeeps = (edge, at, pin)
        pin.runWaiting()
        for _ in 0..<25 where !pin.touched && model.filePresence.asking(in: files) { try await Task.sleep(for: .milliseconds(60)) }
        try await Task.sleep(for: .milliseconds(100)) // laid out
    }

    func savedReadPosition() -> String? {
        #if DEBUG
        if streamScrollFixture != nil { return nil }
        #endif
        if store.clearFloorSeq == nil { return UserDefaults.standard.string(forKey: readKey) }
        let saved = UserDefaults.standard.dictionary(forKey: readKey)
        return ChatStore.restoreReadingLine(history: store.history, savedHistory: saved?["history"] as? String,
                                            line: saved?["line"] as? String)
    }

    var readingScope: ChatReadingCheckpoint.Scope? {
        guard !backgroundActivity, viewing == nil, let chat = model.existingChat(shownKey) else { return nil }
        return .current(in: chat)
    }

    /// Only the checkpoint selected by the last visible layout is needed on departure.
    func rememberReadPosition() {
        #if DEBUG
        if streamScrollFixture != nil { return }
        let projections = ChatBaseline.lifecycle ? ChatBaseline.snapshot()["transcriptProjection", default: 0] : 0
        defer {
            if ChatBaseline.lifecycle {
                scratch.checkpointProjections += ChatBaseline.snapshot()["transcriptProjection", default: 0] - projections
            }
        }
        #endif
        let loadingSavedLine = if case .line = entry { true } else { false }
        guard let position = scratch.reading.leave(scope: readingScope, nearNewest: follow.near,
                                                   landing: loadingSavedLine || follow.mode == .landing || !entered) else { return }
        #if DEBUG || PERF_SIGNPOST
        let boundary: StaticString
        switch position {
        case .newest: boundary = scenePhase == .background ? "Background clear anchor" : "View clear anchor"
        case .line: boundary = scenePhase == .background ? "Background reading anchor" : "View reading anchor"
        }
        let interval = ChatBaseline.begin(boundary)
        defer { ChatBaseline.end(boundary, interval) }
        #endif
        position.save(to: .standard, key: readKey)
        #if DEBUG
        if case .line(let id, _) = position { scratch.checkpointLine = id } else { scratch.checkpointLine = nil }
        if scenePhase == .background {
            if position == .newest { scratch.latestCheckpoints += 1 } else { scratch.savedCheckpoints += 1 }
        }
        #endif
    }

    /// Bound on consecutive automatic top-fill pages per scroll gesture, so a folded viewport that stays blank cannot
    /// page forever without user interaction.
    nonisolated static let autoOlderPageLimit = ChatOlderPagingBudget.defaultLimit
    nonisolated static func autoOlderFillAllowed(used: Int, hasMore: Bool, loading: Bool) -> Bool {
        ChatOlderPagingBudget.autoFillAllowed(used: used, hasMore: hasMore, loading: loading, limit: autoOlderPageLimit)
    }

    /// Requests a wider turn window when the oldest visible row is a collapsed background fold so older hubs that
    /// slice `turns` before background folding clear consecutive background runs cleanly.
    static func olderPageTurns(for lines: [ChatLine]) -> Int {
        let oldest = lines.first {
            if case .day = $0.content { return false }
            return true
        }
        func isBackground(_ line: ChatLine) -> Bool {
            switch line.content {
            case .backgroundGroup, .backgroundFold, .supervision: true
            default: false
            }
        }
        // The phone can present these same rows inside one work disclosure alongside ordinary receipts.
        let foldedBackground = oldest.map { isBackground($0) || $0.processRecords.contains(where: isBackground) } ?? false
        return ChatOlderPagingBudget.pageTurns(oldestIsFoldedBackground: foldedBackground)
    }

    func prefetchOlder() {
        let store = store
        guard userScrolled else { return }
        if store.hasMore, !store.isLoadingOlder {
            guard scratch.olderPaging.begin(hasMore: store.hasMore, loading: store.isLoadingOlder) else { return }
            let key = shownKey
            let turns = Self.olderPageTurns(for: scratch.lines)
            Task { @MainActor in
                defer { scratch.olderPaging.finish() }
                _ = await model.loadOlder(key, turns: turns)
            }
            return
        }
        #if canImport(PersonaAgentSwitch)
        if let next = scratch.nextEngineWindow,
           next.session.sessionID.rawValue != shownKey.sessionID,
           !engineHistory.isFailed(next.session.sessionID.rawValue) {
            Task { await engineHistory.loadNext(window: next, machineRef: shownKey.machineRef, api: model.api(shownKey.group)) }
        }
        #endif
    }

    /// The newest message is at offset 0 of the flipped list: an exact jump, no estimate involved.
    func scrollToEnd(animated: Bool = false) {
        guard scratch.presentationActive else { return }
        scratch.landingKeeps = nil // the line landed on is left: kept, it would pull the list back
        #if DEBUG
        scratch.endJumps += 1
        #endif
        // Reissuing the same SwiftUI edge is a no-op. Layout can move UIKit before its geometry callback, so
        // read and restore the actual offset if an existing edge request is already in place.
        if !animated, position.edge == .top, pin.restoreNewestEdge() { return }
        if animated {
            // On the list itself, as ↓ (`ChatJumpRun`): SwiftUI's animated scroll drew every text it passed again on
            // every frame (#5076). Its stored position is forgotten first, as ↓ does (#4788).
            if let list = pin.list, !Self.swiftUIJumps {
                if pin.holding { pin.release() }
                position = ScrollPosition(idType: String.self)
                jumpRun.start(list) { landedAtNewest(list, again: true) }
                return
            }
            jumpRun.cancel()
            let generation = jumpRun.generation
            withAnimation(Theme.Motion.standard, completionCriteria: .removed) {
                #if DEBUG || PERF_SIGNPOST
                ChatBaseline.count("followWrite")
                #endif
                position.scrollTo(edge: .top)
            } completion: {
                guard jumpRun.generation == generation else { return }
                reconcileNewestGeometry()
            }
        } else {
            #if DEBUG || PERF_SIGNPOST
            ChatBaseline.count("followWrite")
            #endif
            position.scrollTo(edge: .top)
        }
    }

    /// Revealing held-back rows can move UIKit to the end without another SwiftUI geometry callback (#1211).
    /// Read the real final position, including an interrupted jump, rather than forcing following or near=true.
    func reconcileNewestGeometry() {
        guard scratch.presentationActive, model.isSubscribed(shownKey, by: owner), let gap = pin.measuredNewestGap else { return }
        scratch.newestGap = gap
        scratch.atNewest = gap <= 0.5
        setFollow { $0.scrolled(gap: gap) }
    }

    /// On entry / returning to the chat tab: at the newest (already the natural start of the flipped list).
    func settleAtEnd() {
        let generation = jumpRun.generation
        Task { @MainActor in
            await Task.yield()
            if generation == jumpRun.generation, entry == nil, follow.follows { scrollToEnd() }
            try? await Task.sleep(for: .milliseconds(400))
            settled = true
        }
    }

    /// ↓: to the newest end, following, from anywhere and at any moment, a glide included (#3027). On the phone the jump
    /// runs on the list itself (`ChatJumpRun`): it stops the glide where it is, comes from a screen away at most and
    /// says when it is there; then what came in meanwhile is caught up with, and the geometry read from the list.
    func jumpToEnd() {
        #if DEBUG && (os(iOS) || os(visionOS))
        if pin.list?.isDecelerating == true { scratch.glideTaps += 1 }
        #endif
        Haptics.tap()
        invalidateScrollWork()
        entry = nil
        setFollow { $0.follow() }
        if style == .assistant, dock.canReexpandOnJumpToBottom {
            withAnimation(Theme.Motion.state) {
                _ = dock.handleJumpToBottom()
            }
        }
        if let list = pin.list {
            if pin.holding { pin.release() } // a tapped header held in place would put the list back each frame
            // SwiftUI's stored position still says where the user's own scrolling left the list. The jump moves the
            // scroll view, not that position: on the next change of content (the rows held back while reading, let in
            // by this tap; a streamed line; a row laid out taller than guessed) SwiftUI put the list back there, during
            // the jump or after it, and as it was following by then, ↓ was gone and nothing brought it back (#4788).
            // Forgotten here, as `ChatPin` forgets it before it moves the list; the newest end is stored once there.
            position = ScrollPosition(idType: String.self)
            #if DEBUG
            scratch.endJumps += 1
            let tapped = CACurrentMediaTime()
            #endif
            jumpRun.start(list) {
                #if DEBUG
                scratch.jumpMs = Int((CACurrentMediaTime() - tapped) * 1000)
                #endif
                landedAtNewest(list, again: true)
            }
            return
        }
        scrollToEnd(animated: true)
    }

    static let jumpLog = Logger(subsystem: "persona", category: "chat-jump")

    /// ↓'s jump is over: the geometry is read from the list (#1211), and following, SwiftUI's position is the newest end
    /// again, as every other way there leaves it, so what streams in next keeps the list there (it is there already:
    /// nothing moves). A finger that took the list meanwhile has decided already. `again`: a moment later the list is
    /// looked at once more, and if anything took it away from the newest end while it follows, it goes there again.
    func landedAtNewest(_ list: UIScrollView, again: Bool) {
        guard scratch.presentationActive, pin.list === list else { return }
        reconcileNewestGeometry()
        if follow.follows { scrollToEnd() }
        guard again else { return }
        land {
            try await Task.sleep(for: .milliseconds(300))
            guard pin.list === list, follow.follows, !jumpRun.running, !list.isTracking, !list.isDecelerating,
                  let gap = pin.measuredNewestGap, gap > ChatJump.there else { return }
            Self.jumpLog.notice("A jump to the newest landed, then the list moved \(Int(gap), privacy: .public) pt from it: again")
            #if DEBUG
            scratch.jumpSlips += 1
            #endif
            position = ScrollPosition(idType: String.self)
            jumpRun.start(list) { landedAtNewest(list, again: false) }
        }
    }

    /// ↓ shows: the follow state says so, once the chat has settled on entry.
    var arrowShows: Bool { follow.arrow && settled && !pinRising }

    func registerScrollCallbacks() {
        pin.letGo = { [position = $position] in position.wrappedValue = ScrollPosition(idType: String.self) }
        pin.onRising = { [rising = $pinRising] in rising.wrappedValue = $0 }
        pin.toggled = { [weak pin, follow = $follow, landing = $landing, scratch] closing in
            guard let pin else { return (false, false) }
            pin.jumps.cancel()
            if landing.wrappedValue != nil { landing.wrappedValue = nil }
            let how = Self.setFollow(follow, pin: pin) {
                let how = $0.toggledRow(closing: closing, atNewest: scratch.atNewest)
                $0.landed()
                return how
            }
            return (keep: how != .moment, rise: how == .rising)
        }
        pin.landed = { [weak pin, follow = $follow] in
            guard let pin, follow.wrappedValue.anchored else { return }
            Self.setFollow(follow, pin: pin) { $0.follow() }
        }
        pin.keepsPlace = { [weak scratch] in scratch?.landingKeeps != nil }
        #if DEBUG && (os(iOS) || os(visionOS))
        // The page measurements move the list's scroll view themselves (`PagePerf`): tell the chat a finger is on
        // it, as a drag does (`onScrollPhaseChange`), or it keeps following the newest end and puts its stored
        // position back whenever rows come in, and the list never gets far (#4970).
        PagePerf.touchers[ObjectIdentifier(pin)] = { [pin] list, down in
            guard pin.list === list else { return }
            if down {
                invalidateScrollWork()
                scratch.userDragging = true
                scratch.lastUserScroll = .now
                entry = nil
                userScrolled = true
                setFollow { $0.touched() }
                pin.letGo?()
                pin.release() // as a finger lets go of a kept header: it would put the list back (`ChatPin.keepHeld`)
            } else {
                scratch.userDragging = false
                setFollow { $0.released() }
                syncPlanLineShown()
            }
        }
        #endif
        #if DEBUG
        guard ScrollTrace.enabled else { return }
        ScrollTrace.shared.start(owner: ObjectIdentifier(pin), list: { [pin] in pin.list }) { [store, scratch, pin, follow = $follow, frozen = $frozen, position = $position] in
            Self.traceLine(follow: follow.wrappedValue, frozen: frozen.wrappedValue, scratch: scratch, store: store,
                           position: position.wrappedValue) + " sv \(pin.traceFrame) pin \(pin.traceHeld)"
        }
        #endif
    }

    /// Changes the follow state; written back only if it changed (the geometry reports every frame of a scroll, and
    /// each write would evaluate the page again).
    func setFollow(_ change: (inout ChatFollow) -> Void) {
        Self.setFollow($follow, pin: pin, change)
    }

    static func setFollow<Result>(_ follow: Binding<ChatFollow>, pin: ChatPin,
                                          _ change: (inout ChatFollow) -> Result) -> Result {
        var next = follow.wrappedValue
        let result = change(&next)
        guard next != follow.wrappedValue else { return result }
        // Out of a kept hold (↓, sending, the user's scrolling, a jump to a saved place): the pin lets go of the header
        // too; into another hold (folded, another line opened), what was tapped settles first.
        if follow.wrappedValue.anchored, !next.anchored || next.mode == .landing {
            if next.mode == .holding { pin.unkeep() } else { pin.release() }
        }
        follow.wrappedValue = next
        return result
    }

    /// An anchored header (`changeWork`) lost: the steps under it laid out all at once and the lazy list then measured
    /// them taller than it had guessed, so the header went off the top and left the list, and the pin had nothing to
    /// put back (BeautifulUI, #1173's test failed on master too). By id the list lays that row out exactly:
    /// it goes to the top, under the bar as far as `rise` let it, and the pin holds it from there.
    func keepHeader(_ key: String, rise: CGFloat) {
        let target = riseTop
        land {
            for _ in 0..<3 {
                try await Task.sleep(for: .milliseconds(300))
                guard follow.anchored, !scratch.userDragging else { return }
                let y = scratch.workHeadY[key] ?? -.infinity
                if y >= target - 1, y < scratch.listFrame.maxY { return }
                pin.release()
                // Flipped: the scroll view's bottom edge is the top of the screen.
                position.scrollTo(id: key, anchor: .bottomLeading)
                try await Task.sleep(for: .milliseconds(100))
                // The rest on the list itself, as the pin moves it (`ChatPin.list`): a point asked of `ScrollPosition`
                // was taken now as the offset, now as the offset past the content inset at the newest end (80 pt), and
                // the header was left that much short, under the top bar (y 69 for 149, 2026-12-10), where the pin then
                // kept it.
                if let y = scratch.workHeadY[key], scratch.listFrame.height > 0, let list = pin.list {
                    position = ScrollPosition(idType: String.self)
                    // > 0: too high; toward older lowers it.
                    let x = list.contentOffset.x
                    list.setContentOffset(CGPoint(x: x, y: list.contentOffset.y + (target - y)), animated: false)
                }
                try await Task.sleep(for: .milliseconds(100))
                pin.hold(key, slow: true, keep: true)
            }
        }
    }

    /// A header opened or folded: held while it settles (`ChatPin`'s hold), then as before; anchored, until something
    /// ends it (`ChatFollow.hold(anchored:)`).
    func holdFollow(anchored: Bool = false) {
        setFollow { $0.hold(anchored: anchored) }
        scratch.holds += 1
        let n = scratch.holds, generation = jumpRun.generation
        if anchored { return }
        Task { @MainActor in
            try? await Task.sleep(for: .seconds(ChatPin.holdTime))
            guard scratch.holds == n else { return }
            setFollow { $0.endHold() }
            guard jumpRun.generation == generation else { return }
            // Following again short of the newest (folded from an anchored open): back there.
            if follow.follows, !scratch.atNewest { scrollToEnd(animated: true) }
        }
    }

    /// Streamed words are drawn after the lines (`ChatLiveText`'s rule: not once the message is in the rows).
    var liveShown: Bool { store.hasLiveText }
    /// The chat draws live text: the assistant's in the main chat, and an agent's as Claude shows it in any chat of it
    /// (docs/integrations/claude-integration.md "Live replies (MessageDisplay)"), the same way.
    var drawsLive: Bool { !minimalReplies && !backgroundActivity && (style == .assistant || store.liveIsAgents) }

    var minimalReplies: Bool {
        #if os(iOS)
        #if DEBUG
        if streamScrollFixture != nil { return false }
        #endif
        return style == .assistant && !backgroundActivity && horizontalSizeClass == .compact
            && UIDevice.current.userInterfaceIdiom == .phone && prefersMinimalReplies
        #else
        false
        #endif
    }

    /// A delta can arrive before the session reports working. In that gap a quiet status takes the live text slot.
    var showsMinimalReplyProgress: Bool {
        minimalReplies && (frozen?.minimalReplyProgress ?? (liveTurnID == nil && sendPhase == nil && store.hasLiveText))
    }

    var hasLiveTail: Bool {
        showsMinimalReplyProgress || (drawsLive && (frozen.map { !$0.text.isEmpty } ?? store.hasLiveText))
    }

    /// Local feedback is per conversation, never a speculative change to the runtime's session state.
    var sendPhase: ChatSendFeedback.Phase? {
        _ = awaitTick
        guard !backgroundActivity, viewedAgent == nil, let feedback = store.sendFeedback else { return nil }
        // The queue strip already owns queued messages; do not add another progress home for them.
        if store.pending.contains(where: { $0.id == feedback.id }), !shownPending.contains(where: { $0.id == feedback.id }) { return nil }
        return feedback.visible(now: .now)
    }

    /// A message of yours is the newest thing and the agent has not begun on it: no turn running yet, the session at
    /// work or starting up, or the message just sent and the hub not saying working yet (#3853).
    func startingTurn(_ pending: [PendingMessage]) -> Bool {
        // A failed one is going nowhere (and may sit up in the chat, #6023).
        guard pending.contains(where: { $0.state != .failed }), liveTurnID == nil else { return false }
        return status.isActive || session?.starting == true || awaiting == .sending
    }

    var liveTurnID: String? {
        guard case .turn(let t) = store.blocks.last else { return nil }
        // The work is for a message of yours still on its way, not for this turn: that message's getting-ready line
        // stands for it until its copy comes in (`startingTurn`).
        if viewedAgent == nil,
           ChatAwaitingTurn.workIsForPending(shownPending, status: status, stateSince: session?.stateSince,
                                             newestLine: store.newestLineAt) { return nil }
        // Your message is in and nothing answered it yet: running already, before the hub's working comes (#3853).
        if let feedback = store.sendFeedback, feedback.belongs(to: t) {
            if sendPhase == .sending { return nil }
            if sendPhase == .processing { return t.id }
            // Finished local attempts must not be revived by transcript-only speculation.
            return status.isActive ? t.id : nil
        }
        return status.isActive || awaiting.turnID == t.id ? t.id : nil
    }

    /// The live turn's reply, while it is still at work: no cost under it until the turn stops. Waiting on you, the
    /// reply is in, so the cost shows (#5470).
    var hiddenUsageAnswer: String? {
        guard let id = liveTurnID, session?.state != .needsYou,
              case .turn(let turn) = store.blocks.last, turn.id == id,
              let item = turn.answer?.answerItem else { return nil }
        return item.id
    }

    /// Messages sent from here that the transcript does not have yet, minus those Claude holds in its queue (the queue
    /// strip shows them).
    var shownPending: [PendingMessage] { backgroundActivity ? [] : pendingPlacement.chat }

    /// The row's kept messages (#10194) the transcript does not have yet (the row may lag behind the line).
    var keptUndelivered: [UndeliveredMessage] {
        guard !backgroundActivity, let list = session?.undelivered, !list.isEmpty else { return [] }
        return UndeliveredMessage.shown(list, landed: store.items.compactMap(\.clientMsgID),
                                        drawn: (store.pending + store.arriving).map(\.id.uuidString))
    }

    /// What was sent from here and is not in the transcript yet, split between the chat and the queue strip (#1461).
    var pendingPlacement: (strip: [PendingMessage], chat: [PendingMessage]) {
        QueuePlacement.split(store.arriving + store.pending, working: session?.status.isActive == true, queued: session?.queued ?? [],
                             stripShown: (style == .dev || session?.assistant == true))
    }

    /// The wait between a send and the hub's working (`ChatAwaitingTurn`); not for a subagent being viewed.
    var awaiting: ChatAwaitingTurn {
        _ = awaitTick
        guard viewedAgent == nil else { return .none }
        if let feedback = store.sendFeedback {
            if store.pending.contains(where: { $0.id == feedback.id }) || store.arriving.contains(where: { $0.id == feedback.id }) { return .none }
            if case .turn(let turn) = store.blocks.last, feedback.belongs(to: turn) { return .none }
        }
        let failed = session?.failureReason == nil ? nil : (session?.stateSince ?? .distantFuture)
        return ChatAwaitingTurn.of(pending: store.arriving + store.pending, last: store.blocks.last, status: status,
                                   failedSince: failed, now: .now)
    }

    /// When that wait runs out by itself, so the chat stops showing it as started then.
    var awaitDeadline: Date? {
        if let feedback = store.sendFeedback, feedback.phase != .finished { return feedback.deadline }
        return ChatAwaitingTurn.deadline(pending: store.arriving + store.pending, last: store.blocks.last)
    }

    var lastPromptID: String? { store.lastPromptID }

    var userInputIndexTrigger: ChatUserInputIndexLoader.Trigger {
        ChatUserInputIndexLoader.Trigger(
            key: shownKey,
            enabled: layout.on,
            resets: store.resets,
            latestInputID: store.latestIndexedInputID,
            history: store.history,
            reloading: store.isReloadingHistory,
            config: model.api(shownKey.group)?.config,
            includeBeforeClear: store.showingEarlierHistory && (store.clearFloorSeq ?? 0) > 0
        )
    }

    /// A swipe to the right goes from files or Git back to the chat. To the left there is none: on the chat a drag to
    /// the left quotes a message (#1058); files are behind the header's folder button. On the chat it is off: there it
    /// would do nothing, and the system's swipe back from anywhere on a pushed page is the page's (#9971).
    var swipeablePanes: some View {
        #if os(visionOS)
        // A pinch-and-drag scrolls on visionOS; a sideways drag here would take it. The panes switch with their buttons.
        paneContent
        #else
        paneContent
            .gesture(SwipeTo(direction: .right, enabled: style == .dev && pane != .chat) { swipePane(forward: false) })
        #endif
    }

    @ViewBuilder var paneContent: some View {
        #if os(iOS)
        if style == .dev && horizontalSizeClass == .regular {
            workspaceSplitPane()
        } else {
            singlePaneContent
        }
        #else
        singlePaneContent
        #endif
    }

    #if os(iOS)
    @inline(never) func workspaceSplitPane() -> AnyView {
        ChatWorkspaceSplit(
            pane: $pane,
            availablePanes: panes,
            canTerminal: session?.canTerminal == true,
            chatMaxWidth: wideWidth ? Self.wideReadableWidth : Self.readableWidth,
            workspaceTopInset: sideHeaderTopInset
        ) {
            chatPane.stackSegment()
        } chatHeader: {
            if sideBars { sideHeader } else { devChrome }
        } workspace: { selected, inSplit in
            switch selected {
            case .terminal:
                if session?.canTerminal == true {
                    TerminalPanel(key: key, switchTo: switchTo, onKeyboard: terminalKeyboard)
                        .padding(.horizontal, inSplit ? Theme.Space.m : Theme.Space.l)
                        .padding(.bottom, Theme.Space.s)
                        .padding(.top, inSplit ? 0 : (chrome.height - min(chrome.collapse, chrome.maxCollapse)))
                } else {
                    EmptyView()
                }
            case .git: gitWorkspacePane(inSplit: inSplit)
            case .files: fileWorkspacePane(inSplit: inSplit)
            case .chat: EmptyView()
            }
        }
        .stackSegment()
    }
    #endif

    @ViewBuilder var singlePaneContent: some View {
        switch pane {
        case .chat: chatPane.stackSegment().transition(.move(edge: .leading))
        case .terminal:
            if session?.canTerminal == true {
                TerminalPanel(key: key, switchTo: switchTo, onKeyboard: terminalKeyboard)
                    .padding(.horizontal, Theme.Space.l).padding(.bottom, Theme.Space.s)
                    .padding(.top, style == .dev ? chrome.height - min(chrome.collapse, chrome.maxCollapse) : 0)
            } else { chatPane.stackSegment() }
        // Files and Git come in from the right (a swipe to the left), the chat back from the left.
        case .git: gitWorkspacePane(inSplit: false)
        case .files: fileWorkspacePane(inSplit: false)
        }
    }

    @inline(never) func gitWorkspacePane(inSplit: Bool = false) -> AnyView {
        GitPane(machineID: key.machineID, group: key.group, cwd: session?.cwd ?? "", status: sharedGit, review: openReview,
                commentKey: session?.canSend == false ? nil : key)
            #if os(iOS)
            .safeAreaInset(edge: .top, spacing: Theme.Space.flush) {
                if !inSplit { workspaceShortcuts() }
            }
            #endif
            .padding(.top, inSplit ? 0 : headerRoom)
            .transition(.move(edge: .trailing))
            .stackSegment()
    }

    @inline(never) func fileWorkspacePane(inSplit: Bool = false) -> AnyView {
        FilesPane(machineID: key.machineID, group: key.group, cwd: session?.cwd ?? "", git: git, key: key,
                  reloadGit: { await loadGit() }, reveal: $filesReveal, transfers: folderTransfers)
            #if os(iOS)
            .safeAreaInset(edge: .top, spacing: Theme.Space.flush) {
                if !inSplit { workspaceShortcuts() }
            }
            #endif
            .padding(.top, inSplit ? 0 : headerRoom)
            .transition(.move(edge: .trailing))
            .stackSegment()
    }

    /// Typing on the terminal folds the header to its slim bar, so the rows over the keyboard go to the terminal; the
    /// keyboard going down opens it again.
    func terminalKeyboard(_ up: Bool) {
        guard style == .dev else { return }
        chrome.fold(to: up ? chrome.maxCollapse : 0, animation: Theme.Motion.layout)
    }

    /// Where a long code block's title bar stays while the block scrolls under the header (`ReplyCodeBlock`, #25186): under
    /// the Agents header as it is folded now, read where the bar is drawn; under the others' room, which does not fold.
    var codeBarTop: CodeBarTop {
        if backgroundActivity { return .room(0) }
        return style == .dev && !sideBars ? .header : .room(headerRoom)
    }

    /// The custom header's full height (Agents; the assistant's floating bar): the other panes sit below it, the chat
    /// list scrolls under it.
    var headerRoom: CGFloat {
        #if os(iOS)
        if compactFloatingActive {
            return CompactFloatingChromeMetrics.topScrollRoom + (style == .assistant ? topExtra : 0)
        }
        #endif
        // Asked of the whole header, then less what of it stands beside the status bar (`ChatChrome.lift`).
        let lift = style == .dev && !sideBars ? chrome.lift : 0
        return Self.effectiveHeaderRoom(
            style: style,
            backgroundActivity: backgroundActivity,
            sideBars: sideBars,
            composerTyping: composerTyping,
            sideHeaderHeight: sideHeaderHeight,
            sideTopInset: sideHeaderTopInset,
            chromeHeight: chrome.height + lift,
            assistantRoom: AssistantTopBar.room(railEdge),
            topExtra: topExtra
        ) - lift
    }

    /// Pure clearance calculation for transcript top margins and banners, ensuring the first message always begins
    /// cleanly below the entire header (including `SiblingTabs` / `GoalBar` rows) even before the first layout pass.
    nonisolated static func effectiveHeaderRoom(
        style: ChatStyle,
        backgroundActivity: Bool,
        sideBars: Bool,
        composerTyping: Bool,
        sideHeaderHeight: CGFloat,
        sideTopInset: CGFloat,
        chromeHeight: CGFloat,
        assistantRoom: CGFloat,
        topExtra: CGFloat
    ) -> CGFloat {
        if backgroundActivity { return 0 }
        guard case .dev = style else { return assistantRoom + topExtra }
        if sideBars {
            if composerTyping { return max(sideHeaderHeight, Theme.Space.m) }
            return max(sideHeaderHeight, sideTopInset + AssistantTopBar.height)
        }
        return max(chromeHeight, AssistantTopBar.height)
    }

    /// Git only for repositories, files only when we know the directory; the assistant has neither.
    var panes: [SessionPane] {
        guard let session else { return [.chat] }
        return AgentMenuFacts.panes(session, git: AgentMenuRouting.shared.gitStatus(session))
    }

    var paneBadges: [SessionPane: String] {
        AgentMenuFacts.paneBadges(session.flatMap { AgentMenuRouting.shared.gitStatus($0) })
    }

    var sharedGit: Binding<GitStatus?> {
        Binding(get: { git }, set: { new in
            if let session { AgentMenuRouting.shared.store.set(new, for: .init(session: session.key, cwd: session.cwd)) }
        })
    }

    func loadGit() async {
        guard style == .dev, let session, !session.cwd.isEmpty, let api = model.api(session.group) else { return }
        await AgentMenuRouting.shared.store.load(.init(session: session.key, cwd: session.cwd), api: api)
    }

    /// The chat is an upside-down list (newest first, flipped back on screen), the way chat apps do it: the newest
    /// message sits at scroll offset 0, so opening the page, following new messages and ↓ are exact jumps to 0 — a
    /// lazy stack never has to estimate its way to the bottom (that is what left pages blank). Older pages load at the
    /// far end and never push what you are reading.
    @ViewBuilder var chatPane: some View {
        // The list above, the composer below — stacked, not overlaid: with the keyboard up the whole page gets
        // shorter and the newest message (offset 0 of the flipped list) stays right above the composer.
        let floatingCollapsed = compactFloatingCollapsed
        let under = floatingCollapsed ? 0 : underFooter
        VStack(spacing: 0) {
            // A hairline above the list: a scroll view touching the top safe area extends under it and adds its
            // inset — at the wrong end once flipped. Not touching it, the list gets no safe area at all (the
            // composer below keeps it off the bottom and the keyboard).
            Color.clear.frame(height: Theme.Size.line)
            if editBranches.viewingHistory {
                HistoryBranchBanner(
                    banner: branchProjection.banner,
                    loading: editBranches.loadingBranchID != nil,
                    error: editBranches.branchError,
                    partial: branchProjection.activePayload?.partial == true,
                    archivedNotice: editBranches.archivedNotice,
                    onRetry: { editBranches.retrySelectedBranch(key: shownKey, model: model) },
                    onReturn: { invalidateScrollWork(); editBranches.returnToCurrent() }
                )
                .padding(.top, headerRoom)
            } else if store.shouldShowItemsLoadError {
                ItemsLoadErrorBanner(
                    kind: store.pageErrorKind ?? .failed,
                    detail: store.pageError,
                    retrying: store.retryingItems,
                    autoRetryPending: store.autoRetryPending,
                    onRetry: { model.retryLoadItems(shownKey) }
                )
                .padding(.top, headerRoom)
            }
            ChatRegion(name: "ChatTranscript.body") {
                chatScroll()
                    // Run on under the home indicator past the footer (`floatsComposer`) without taking its inset: safe
                    // areas land on the wrong end of the flipped list, which keeps its own room (`underFooter`).
                    .ignoresSafeArea(.container, edges: (floatsComposer || floatingCollapsed) ? .bottom : [])
                    // Use the same overlap as the flipped list's content margin, including the bottom safe area.
                    .overlay(alignment: .bottom) {
                        if !floatingCollapsed {
                            Self.footerFog(under: under, floatsComposer: floatsComposer,
                                           hasStatusRows: style == .assistant || footerPlan != nil, layout: layout)
                        }
                    }
                    // The navigator and the arrow keep to the part of the list over the footer.
                    .overlay { if layout.on { EdgeScrubOverlay(state: scrub).padding(.bottom, under) } }
                    .modifier(EdgeScrubbing(on: layout.on, band: scrubBand, changed: scrubbed))
                    .stackSegment()
                    .onChange(of: userInputIndexTrigger, initial: true) { _, next in
                        scratch.inputIndexLoader().note(next)
                    }
                    .tabActiveTask(id: shownKey) {
                        await runUserInputIndexLoader()
                    }
                    // not `tabActiveTask`: the app coming back to the front asks nothing (#10297)
                    .task(id: "\(shownKey)|\(session?.permissionMode ?? "")|\(session?.bypassPending == true)") {
                        await loadModeChanges()
                    }
                    .tabActiveTask(id: navigationJump) {
                        guard let mark = navigationJump else { return }
                        await jumpToInput(mark)
                    }
                    .stackSegment()
                    .overlay(alignment: .bottomTrailing) {
                        if !floatingCollapsed { arrowLayer.padding(.bottom, under) }
                    }
                    #if DEBUG
                    .overlay(alignment: .topLeading) { if Self.scrollProbe || streamScrollFixture != nil { scrollState } }
                    .screenProbe("chat", page: style == .assistant ? "assistant" : "agents",
                                 ChatShown(key: shownKey.machineID + "/" + shownKey.sessionID, appeared: appearCount, highlighted: quoteFlash?.line))
                    .overlay(alignment: .topLeading) {
                        #if DEBUG
                        if UnfoldTrace.enabled { unfoldProbe } else if ScreenProbe.enabled { rowsProbe }
                        #else
                        if ScreenProbe.enabled { rowsProbe }
                        #endif
                    }
                    #endif
            }
            // It may get as short as the cards make it while the keyboard is up (its margins set no minimum of their own).
            .frame(minHeight: .zero)
            // On behind the top of the footer, which is drawn after it, over it (`underFooter`).
            .padding(.bottom, -under)
            // A stack of its own, laid out before the list (which may get as short as nothing): with an attachment over the
            // shell's composer (a photo, a quote) the footer kept its height while the draft grew, and the field held a line
            // and a half of it, cut at its top (#3703, the open iPhone Duo on its side with the keyboard up). Priority on
            // the region alone did not do it. Not the classic composer's island, which takes what it is offered until it
            // has measured itself.
            if !floatingCollapsed {
                ChatRegion(name: "ChatFooter.body") {
                    VStack(alignment: .leading, spacing: 0) {
                        #if os(iOS)
                        directionClearFooter
                        #endif
                        pickOrFooter
                    }
                    .frame(maxWidth: readingMeasure, alignment: .leading)
                    .frame(maxWidth: .infinity)
                }
                    // Never wider than the page offers, whatever it holds (#18438). Pinning leading alignment keeps
                    // the action bar and composer horizontally anchored across keyboard height transitions (#32101).
                    .frame(minWidth: .zero, maxWidth: .infinity, alignment: .leading)
                    .layoutPriority(usesShellComposer ? 1 : 0)
                    #if os(iOS)
                    .overlay(alignment: .top) { MessageCopyToast(menu: menu) }
                    #endif
                    // What the footer takes of the page: the pending cards grow into the rest while the keyboard is up.
                    // Exact, like the cards' own height inside it (`PendingCards.shown`): the cards take one from the other for
                    // what the footer holds besides them, which must not move with their own height (#1580).
                    .onGeometryChange(for: CGFloat.self) { geometry in
                        #if DEBUG || PERF_SIGNPOST
                        ChatBaseline.count("footerMeasurement")
                        #endif
                        return geometry.size.height
                    } action: { h in
                        if abs(footerRoom.footer - h) >= 0.5 { footerRoom.footer = h }
                    }
                    #if DEBUG
                    // Where the foot of the conversation actually landed on the window, noted with the shell's events so
                    // a test can read the whole history after a push instead of racing it (#25538): the footer went below
                    // the screen for about a frame as a chat was pushed, which no query made in time could catch.
                    .onGeometryChange(for: CGFloat.self) {
                        $0.frame(in: .global).maxY // perf-ok: DEBUG only, one scalar, no release cost
                    } action: { y in
                        ShellTrace.shared.note("footer \(Int(y.rounded()))")
                    }
                    #endif
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
        }
        #if os(iOS)
        .overlay(alignment: .bottomTrailing) {
            if floatingCollapsed {
                compactFloatingBottomOverlay()
            }
        }
        .background {
            if compactFloatingActive {
                compactFloatingObservers()
            }
        }
        #endif
        // The height the page offers, even when what is in it is taller: the pending cards size themselves by it. A
        // frame with both bounds takes the offered size whatever the content (not a design value: no token for it).
        .frame(minHeight: .zero, maxHeight: .infinity)
        #if os(iOS)
        // On unfolded iPhone Duo landscape (with no docked software keyboard), ignore the container's bottom safe area
        // and apply `DuoExpandedBottomLayout.restingBottomClearance` inside `mainFooter` so the composer aligns with
        // the left sidebar footer instead of stacking full `safeAreaInsets.bottom + Theme.Space.s`.
        .ignoresSafeArea(.container, edges: duoLandscapeBottomClearance != nil ? .bottom : [])
        #endif
        // A floating keyboard floats over the page: the composer stays at the bottom, the list keeps its height (#2565).
        .keepsHeightUnderUndockedKeyboard()
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { h in
            if abs(footerRoom.height - h) >= 1 { footerRoom.height = h }
        }
        .onGeometryChange(for: CGFloat.self) { $0.safeAreaInsets.bottom } action: { b in
            if abs(paneSafeBottom - b) >= 1 { paneSafeBottom = b }
        }
        // As short as the list may get while the keyboard is up: the header over it (folded or not) and the hairline above
        // it. The cards take the rest (#1912).
        .onChange(of: headerRoom, initial: true) { _, h in
            footerRoom.listFloor = Theme.Size.line + Theme.Space.s // and a gap over 「N 个待处理」
            footerRoom.fixedHeader = h
            footerRoom.chrome = style == .dev && !sideBars ? chrome : nil
            pin.riseTop = scratch.listFrame.minY + h + Theme.Space.l // `riseTop`, with the header's new height
        }
        .background {
            ChatCodexFollowDriver(
                key: key,
                awaitingPane: session?.awaitingFirstMessage == true ? session?.paneID : nil,
                model: model
            ) { next in
                switchTo(next)
            }
        }
        .environment(\.chatLayout, layout)
        .modifier(ReplyUsageLoader(
            items: store.items,
            lines: currentLines(),
            persona: style == .assistant,
            hideAnswerID: hiddenUsageAnswer,
            canAsk: model.api(shownKey.group) != nil,
            group: shownKey.group,
            catalog: { ids in
                guard let api = model.api(shownKey.group) else { throw CancellationError() }
                return try await api.catalogPrices(ids)
            }))
        .stackSegment()
        .environment(\.openSubagent, actions.openSubagent)
        .environment(\.openChildSession, childOpener)
        .environment(\.openPlan, actions.openPlan)
        .environment(\.subagentsByCall, subagentsByCall)
        .environment(\.childSessionRows, Dictionary(scratch.childRows.map { ($0.key, $0) }, uniquingKeysWith: { _, newer in newer }))
        .environment(\.showsChildHarness, style != .assistant)
        .task(id: model.revealChild) {
            guard let reveal = model.revealChild,
                  let target = ChildSessionLines.target(matching: reveal, in: ChatLines.navigationLines(currentLines())) else { return }
            if let sid = target.supervisionID { revealRecord(sid) }
            if !isOpen(target.groupID) { flipWork(target.groupID) }
        }
        .stackSegment()
        .environment(\.workflowChat, key)
        .environment(\.chatActions, actions)
        .environment(\.subagentParent, key)
        .environment(\.openFold, actions.openFold)
        .environment(\.taskIndex, store.tasks)
        .environment(\.jumpToCall, actions.jumpToCall)
        .environment(\.openQuote, actions.openQuote)
    }

    /// How the chat draws (#1666): the new conversation layout in Persona's conversations on iPhone and iPad.
    var layout: ChatLayout {
        var layout = ChatLayoutSettings.shared.layout(assistant: style == .assistant)
        layout.reading = layout.on && !backgroundActivity && shell?.phoneChats == true
        return layout
    }

    /// Resolves the list's live window frame on demand (only when an edge-scrub touch begins/moves) from the attached
    /// `UIScrollView`, avoiding per-frame `.frame(in: .global)` geometry updates during horizontal shell/drawer slides.
    func listWindowFrame() -> CGRect {
        if let list = pin.list, list.window != nil {
            var f = list.convert(list.bounds, to: nil)
            if scratch.listFrame.height > 0 { f.size.height = min(f.height, scratch.listFrame.height) }
            return f
        }
        return scratch.listFrame
    }

    /// Where a finger held still opens the right-edge navigator (window coordinates): the band along the list's right
    /// edge, below the top bar floating over it.
    var scrubBand: () -> CGRect {
        let room = headerRoom
        return {
            let f = listWindowFrame()
            return CGRect(x: f.maxX - Theme.Size.edgeBand, y: f.minY + room, width: Theme.Size.edgeBand, height: max(0, f.height - room))
        }
    }

    #if os(iOS)
    /// The right-edge navigator's finger (`EdgeScrubGesture`): opens on the messages the user typed, picks as it moves,
    /// goes to the picked one as it lets go, if it moved to one (#2615).
    func scrubbed(_ p: CGPoint, _ phase: UIGestureRecognizer.State) {
        let windowFrame = listWindowFrame()
        let y = p.y - windowFrame.minY
        switch phase {
        case .began:
            let opened = withAnimation(Theme.Motion.state) {
                scrub.open(navigationMarks(), height: scratch.listFrame.height, top: headerRoom, at: y)
            }
            if opened { EdgeScrubHaptics.open() }
        case .changed:
            if scrub.move(to: y) { EdgeScrubHaptics.tick() }
        case .ended:
            // The tick it opened on is only where the finger happened to be: letting go there is no choice.
            let chosen = scrub.moved
            if let mark = withAnimation(Theme.Motion.state, { scrub.close() }), chosen { navigationJump = mark }
        default:
            withAnimation(Theme.Motion.state) { _ = scrub.close() }
        }
    }
    #else
    func scrubbed(_ p: CGPoint, _ phase: Int) {}
    #endif

    /// Derive only when opening the navigator, never on scroll frames. Loaded history expands the initial window.
    func navigationMarks() -> [EdgeMark] {
        ChatUserNavigation.marks(index: userInputIndex?.key == shownKey ? userInputIndex?.index : nil,
                                 lines: currentLines(), history: store.history, revealingOlder: userScrolled)
    }

    func runUserInputIndexLoader() async {
        let key = shownKey, store = store, loader = scratch.inputIndexLoader()
        loader.note(userInputIndexTrigger)
        await loader.run(
            for: key,
            fetch: { targetKey in
                guard let api = model.api(targetKey.group) else { throw CancellationError() }
                let includesEarlierItems = store.showingEarlierHistory && (store.clearFloorSeq ?? 0) > 0
                return try await api.userInputIndex(targetKey, includeBeforeClear: includesEarlierItems)
            },
            reload: { targetKey in
                await model.reload(targetKey, shouldApply: { !Task.isCancelled && shownKey == targetKey })
            },
            currentHistory: { store.history },
            apply: { result in
                guard shownKey == result.key else { return }
                userInputIndex = (result.key, result.index)
            }
        )
    }

    /// An Agent's chat reads its permission mode changes when it opens and when its mode changes, nothing else: not on a
    /// timer, a refresh, the page shown again or the app back in front (one request; the energy lane counts them). A
    /// restart into Full access queued or called off (`bypassPending`) counts as a change of mode: the mode stays the
    /// same, and its line would only show on reopening (#11410). After a change of mode it looks once more 2 s later: the
    /// manager records the change as the node answers, which can be a moment after the row says the new mode. Off the
    /// main actor; a failure (an older hub, offline) keeps what there was and asks again next time. Persona's own
    /// conversations have none.
    func loadModeChanges() async {
        guard style == .dev, let api = model.api(shownKey.group) else { return }
        let key = shownKey, read = "\(key)|\(session?.permissionMode ?? "")|\(session?.bypassPending == true)"
        guard modeChangesRead != read else { return }
        let modeChanged = modeChangesRead?.hasPrefix("\(key)|") == true
        for wait in modeChanged ? [0, 2] : [0] {
            if wait > 0 { try? await Task.sleep(for: .seconds(wait)) }
            guard !Task.isCancelled, let changes = try? await api.modeChanges(key), !Task.isCancelled, shownKey == key else { continue }
            modeChangesRead = read
            // none (most chats), or the same again: nothing to draw again
            if changes.isEmpty && modeChanges?.key != key { continue }
            if modeChanges?.key == key && modeChanges?.changes == changes { continue }
            modeChanges = (key, changes)
        }
    }

    /// A released choice may not be in the two-turn tail yet. Load contiguous, folded pages only on that choice.
    /// Both the request and every wait are bounded and fenced against leaving the page or rewriting its history.
    func jumpToInput(_ mark: EdgeMark) async {
        invalidateScrollWork()
        let generation = jumpRun.generation
        let key = shownKey, store = store, history = store.history
        guard let api = model.api(key.group) else { return }
        let opening = questionReadOpening
        defer { if navigationJump == mark { navigationJump = nil } }
        let deadline = ContinuousClock.now + .seconds(60)
        // An older page came in for this pick: the line is far from anything laid out (#25685).
        var loadedOlder = false
        for _ in 0...Self.entryPageLimit {
            guard jumpRun.generation == generation, !Task.isCancelled, shownKey == key, store.history == history,
                  model.api(key.group)?.config == api.config, ContinuousClock.now < deadline else { return }
            while (store.isRebuilding || store.isLoadingOlder), !Task.isCancelled, ContinuousClock.now < deadline {
                try? await Task.sleep(for: .milliseconds(20))
            }
            guard jumpRun.generation == generation, !Task.isCancelled, shownKey == key, store.history == history, ContinuousClock.now < deadline else { return }
            if let line = ChatUserNavigation.line(for: mark, lines: currentLines()) {
                #if os(iOS)
                if let receipt = line.questionRead, let (hub, conversation) = opening { hub.jump(receipt, in: conversation) }
                #endif
                if loadedOlder { landOnLoadedLine(line.id) } else { jumpToLine(line.id) }
                return
            }
            #if os(iOS)
            if store.showingEarlierHistory, let seq = mark.seq, seq <= (store.clearFloorSeq ?? -1) {
                directionLinkRequest = mark.id
                return
            }
            #endif
            guard store.hasMore, let first = store.items.first(where: { $0.seq > (store.clearFloorSeq ?? -1) }) else { break }
            store.isLoadingOlder = true
            do {
                let foldQuery = model.historyFoldQuery(for: key)
                let page = try await api.items(key, beforeSeq: first.seq, turns: ChatUserNavigation.initialCount,
                                               foldBackground: foldQuery.foldBackground,
                                               timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses)
                store.isLoadingOlder = false
                guard jumpRun.generation == generation, !Task.isCancelled, shownKey == key, store.history == history,
                      model.api(key.group)?.config == api.config,
                      page.history == nil || page.history == history else { return }
                guard let earlier = page.items.first, earlier.seq < first.seq else { break }
                store.prepend(page.items, hasMore: page.hasMore)
                store.recordTimelineEntries(page.timelineEntries)
                loadedOlder = true
            } catch {
                store.isLoadingOlder = false
                if error.isHistoryNotFound, !Task.isCancelled, shownKey == key, store.history == history,
                   model.api(key.group)?.config == api.config { store.prepend([], hasMore: false) }
                if !Task.isCancelled { model.show(error) }
                return
            }
        }
        if !Task.isCancelled { model.show(APIError(status: 0, message: String(localized: "Couldn't load this message. Try again."))) }
    }

    /// Brings a line of the loaded chat to the middle of the list and lights it up, as a quote's does; the list stops
    /// following the newest.
    func jumpToLine(_ id: String) {
        userScrolled = true
        entry = nil
        setFollow { $0.read() }
        land {
            withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.standard) { position.scrollTo(id: id, anchor: .center) }
            try await Task.sleep(for: .milliseconds(250))
            quoteFlash = QuoteFlashMark(line: id)
        }
    }

    /// A line that came in with an older page just now (the navigator's pick, #25685): neither it nor the rows between
    /// it and the screen have been laid out, so an animated scroll aimed by their estimated heights and came to rest a
    /// message or two off it, either way. It is put there at once, looked for again once the rows around it are laid
    /// out, as a chat opening on its saved place lands (`landEntry`), and then lit up.
    func landOnLoadedLine(_ id: String) {
        userScrolled = true
        entry = nil
        setFollow { $0.read() }
        let key = shownKey
        land {
            guard shownKey == key else { return }
            position.scrollTo(id: id, anchor: .center)
            try await Task.sleep(for: .milliseconds(300))
            // A finger that took the list meanwhile has decided where it reads.
            guard shownKey == key, pin.list?.isTracking != true else { return }
            position.scrollTo(id: id, anchor: .center)
            try await Task.sleep(for: .milliseconds(100))
            guard shownKey == key else { return }
            quoteFlash = QuoteFlashMark(line: id)
        }
    }

    /// A note's or a to-do's block from Add as Context (#3721) leads back to it, as a card's link does
    /// (`persona://kb/<kind>/<id>`, `persona://task/<id>`); false for any other block.
    func openContextLink(_ ref: ContextRef) -> Bool {
        guard ref.kind == "context", let c = URLComponents(string: ref.url), c.scheme == "persona" else { return false }
        let parts = c.percentEncodedPath.split(separator: "/").compactMap { String($0).removingPercentEncoding }
        switch c.host {
        case "task" where parts.count == 1:
            TasksStore.shared.detailTask = parts[0]
            return true
        case "kb" where parts.count >= 2 && KBKind(rawValue: parts[0]) != nil:
            let id = parts.dropFirst().joined(separator: "/")
            openedKnowledge = KBEntry(kind: parts[0], id: id, name: id, relevance: 0)
            return true
        default:
            return false
        }
    }

    /// From a quote in a sent bubble to the message it quotes (#986): brought to the middle of the list and lit up
    /// for a moment. False when it is not in the loaded chat (an older page, another conversation): the block shows
    /// its whole text instead.
    /// `hold`: how long the message stays lit (`Theme.Quote.landingHold` where the chat opened at it).
    func jumpToQuoted(_ ref: ContextRef, hold: Duration = Theme.Quote.flashHold) -> Bool {
        if ref.isForward { return openForwarded(ref) }
        if openContextLink(ref) { return true }
        guard ref.kind == "quote", !ref.msg.isEmpty else { return false }
        let opening = questionReadOpening
        if jumpToMessage(ref.msg, hold: hold, opening: opening) { return true }
        #if os(iOS)
        if store.clearFloorSeq != nil {
            directionLinkRequest = ref.msg
            return true
        }
        #endif
        let msgID = ref.msg
        land {
            if await editBranches.openArchivedItemIfFound(key: shownKey, itemID: msgID, model: model) {
                try await Task.sleep(for: .milliseconds(120))
                _ = jumpToMessage(msgID, hold: hold, opening: opening)
            }
        }
        return false
    }

    /// Finds the pending cards' messages in the loaded chat (`CardSource`) and how View in Chat goes to one (#9392).
    func findCardSources() {
        let items = store.items
        var found: [String: String] = [:]
        for card in pendingCards where card.interaction.sessionKey == shownKey {
            found[card.id] = CardSource.item(for: card.interaction, in: items)
        }
        if cardSources.items != found { cardSources.items = found }
        // After the card has folded (`InteractionPanel`): the list's new height first, then the jump, which lands where
        // the list measured it.
        cardSources.open = { id in
            let opening = questionReadOpening
            land {
                try await Task.sleep(for: .milliseconds(400))
                _ = jumpToMessage(id, opening: opening)
            }
        }
    }

    /// Brings message `msg` (an item's id) of the loaded chat to the middle of the list and lights it up for `hold`, opening
    /// the work line it is folded in; the list stops following the newest. False when it is not in the loaded chat.
    func jumpToMessage(_ msg: String, hold: Duration = Theme.Quote.flashHold,
                               opening: ChatQuestionReadDisplay.Opening?, stillMatches: (() -> Bool)? = nil) -> Bool {
        var target: String?
        var lines = currentLines()
        if let record = ChatLines.processRecord(holding: msg, in: lines), stillMatches?() != false {
            var t = Transaction()
            t.disablesAnimations = true
            withTransaction(t) {
                if case .feed = record.content {
                    if let owner = ChatLines.processOwner(of: record.id, in: lines), !isOpen(owner) { flipWork(owner) }
                } else {
                    revealRecord(record.id)
                }
            }
            lines = currentLines()
            if record.id == msg || record.id == "feed-" + msg { target = record.id }
        }
        for line in lines {
            switch line.content {
            case .supervisionInput(let item) where item.id == msg && line.processParentID != nil:
                target = line.id
            case .row, .recaps, .answerPart:
                if line.holds(msg) {
                    target = line.id
                    #if os(iOS)
                    if let receipt = line.questionReadPart?.target, let (hub, conversation) = opening, stillMatches?() != false {
                        hub.jump(receipt, in: conversation)
                    }
                    #endif
                }
            case .work(let wid, let items, let live, _, _):
                // The agent's words before its last ones are in the work line: open it, go to that step.
                if let item = items.first(where: { if case .text(let i) = $0 { i.id == msg } else { false } }) {
                    if !isOpen(wid, live: live) {
                        var t = Transaction()
                        t.disablesAnimations = true
                        withTransaction(t) { flipWork(wid) }
                    }
                    target = wid + "/" + item.id
                }
            case .workStep(let group, let item, _):
                if case .text(let i) = item, i.id == msg { target = group + "/" + item.id }
            default: break
            }
            if target != nil { break }
        }
        guard let target else { return false }
        userScrolled = true
        setFollow { $0.read() }
        land {
            try await Task.sleep(for: .milliseconds(120)) // an opened work line's steps are laid out first
            guard stillMatches?() != false else { return }
            withAnimation(Theme.Motion.standard) { position.scrollTo(id: target, anchor: .center) }
            try await Task.sleep(for: .milliseconds(250))
            guard stillMatches?() != false else { return }
            quoteFlash = QuoteFlashMark(line: target, hold: hold)
        }
        return true
    }

    /// A forward's card (#3807): its original chat, at the message, when this app has that chat; else the card opens to
    /// the whole text.
    func openForwarded(_ ref: ContextRef) -> Bool {
        guard let o = ForwardMessage.origin(ref) else { return false }
        let origin = SessionKey(group: key.group, machineID: o.machine, sessionID: o.session)
        guard model.session(origin) != nil else { return false }
        model.openLinked(origin, item: o.item)
        return true
    }

    /// Finds the rendered line id for `toolUseID` after its enclosing supervision/work/run lines have been opened.
    func renderedLineID(forCall id: String, in lines: [ChatLine]) -> String? {
        for line in lines {
            switch line.content {
            case .workStep(_, .step(.call(let c)), _) where c.use.toolUseID == id:
                return line.id
            case .agentOut(_, let c) where c.use.toolUseID == id:
                return line.id
            case .collaboration(let activity) where activity.call.use.toolUseID == id:
                return line.id
            case .agents(_, let calls, _, _) where calls.contains(where: { $0.use.toolUseID == id }):
                return line.id
            case .row(.tools(let steps)) where steps.contains(where: { if case .call(let c) = $0 { c.use.toolUseID == id } else { false } }):
                return line.id
            default:
                break
            }
        }
        return nil
    }

    /// From a background task's notice to the call that started it: opens the work line it is folded in and brings
    /// the step into view (rows of the newest end hold still; the list stops following it).
    func jumpToCall(_ id: String) {
        func holds(_ steps: [ToolStep]) -> String? {
            for case .call(let c) in steps where c.use.toolUseID == id { return c.id }
            return nil
        }
        func locate(in lines: [ChatLine], supervisionID: String? = nil) -> (supervisionID: String?, target: String)? {
            for line in lines {
                switch line.content {
                case .work(let wid, let items, let live, _, _):
                    let steps = items.compactMap { if case .step(let s) = $0 { s } else { nil } }
                    if let step = holds(steps) {
                        var t = Transaction()
                        t.disablesAnimations = true
                        if let sid = supervisionID { withTransaction(t) { revealRecord(sid) } }
                        if !isOpen(wid, live: live) {
                            withTransaction(t) { flipWork(wid) }
                        }
                        if StyleSpec.current.components == .beautiful, let run = runID(holding: step, group: wid, items: items), !isRunOpen(run) {
                            withTransaction(t) { _ = openRuns.insert(run) }
                        }
                        let resolved = renderedLineID(forCall: id, in: currentLines()) ?? (wid + "/" + step)
                        return (supervisionID, resolved)
                    }
                case .row(.tools(let steps)):
                    if holds(steps) != nil {
                        if let sid = supervisionID {
                            var t = Transaction()
                            t.disablesAnimations = true
                            withTransaction(t) { revealRecord(sid) }
                        }
                        return (supervisionID, line.id)
                    }
                case .collaboration(let activity) where activity.call.use.toolUseID == id:
                    if let sid = supervisionID {
                        var t = Transaction()
                        t.disablesAnimations = true
                        withTransaction(t) { revealRecord(sid) }
                    }
                    return (supervisionID, line.id)
                case .supervision(let sid, let inner, _, _):
                    if let found = locate(in: inner, supervisionID: supervisionID ?? sid) { return found }
                case .backgroundGroup(let gid, let members, _, _):
                    for member in members {
                        guard case .round(let round) = member else { continue }
                        if let found = locate(in: [round], supervisionID: gid) { return found }
                    }
                default: break
                }
            }
            return nil
        }
        guard let found = locate(in: ChatLines.navigationLines(currentLines())) else {
            Haptics.attention()
            return
        }
        let target = found.target
        userScrolled = true
        setFollow { $0.read() }
        Haptics.tap()
        land {
            try await Task.sleep(for: .milliseconds(160)) // the opened work line's steps are laid out first
            withAnimation(Theme.Motion.standard) { position.scrollTo(id: target, anchor: .center) }
        }
    }

    /// Opening a work line the page folded fetches its steps (docs/protocol/protocol.md「Folded work」).
    /// The pin holds the work line's header until they are in (`ChatPin.awaiting`, #3757).
    var openFold: (Item) async throws -> Void {
        #if canImport(PersonaAgentSwitch)
        { [model, shownKey, pin, engineHistory] fold in
            try await pin.awaiting {
                if let legSessionID = engineHistory.sourceSessionID(forFold: fold) {
                    try await engineHistory.expandFold(
                        sessionID: legSessionID,
                        fold: fold,
                        machineRef: shownKey.machineRef,
                        api: model.api(shownKey.group)
                    )
                    return
                }
                try await model.unfold(shownKey, fold)
            }
        }
        #else
        { [model, shownKey, pin] fold in try await pin.awaiting { try await model.unfold(shownKey, fold) } }
        #endif
    }

    @inline(never) func buildFooter() -> AnyView {
        if backgroundActivity {
            return EmptyView().stackSegment()
        } else if let a = viewedAgent {
            return footerSubagent(a)
        } else if editBranches.viewingHistory {
            return footerHistory()
        } else if session?.unlisted == true {
            return footerMissingReason(String(localized: "This session is view-only"))
        } else if showsArchivedNotice {
            return footerArchived()
        } else {
            // No room of its own above: the list's margin at its newest end is the room over its first row (`newestGap`).
            #if os(iOS)
            if horizontalSizeClass == .regular {
                return regularFooter()
            } else {
                return buildMainFooter()
            }
            #else
            return buildMainFooter()
            #endif
        }
    }

    #if os(iOS)
    @inline(never) func regularFooter() -> AnyView {
        VStack(spacing: 0) {
            duoStatusBar()
            buildMainFooter()
        }
        .stackSegment()
    }
    #endif

    #if os(iOS)
    /// Isolated stack segment so `footer` stays lean on compact iPhones (`MainPagesStackTests`, #36129).
    /// Renders only non-duplicated interactive controls (backing direction to-do link and active working Steer/Queue
    /// toggle); hides completely (`EmptyView`) when neither applies.
    @inline(never) func duoStatusBar() -> AnyView {
        // On Assistant chats, the Steer/Queue toggle is merged directly into `AssistantActionBar`'s single horizontal
        // row so status controls never stack into two rows above the composer.
        guard style == .dev else {
            return EmptyView().stackSegment()
        }
        let steerPref: Bool? = session.flatMap { s in
            guard s.steersQueue else { return nil }
            return model.followUpPreference(for: s) ?? false
        }
        let compactPanes = pane != .chat
        return ChatAgentStatusBar(
            sessionKey: key,
            isWorking: status.isActive,
            compactPanes: compactPanes,
            steerMode: steerPref,
            onToggleSteer: steerPref == nil ? nil : {
                guard let current = steerPref else { return }
                Haptics.tap()
                Task { await model.setInterjectBackground(!current) }
            }
        )
        .stackSegment()
    }
    #endif

    // The footer's other branches, each in a function of its own (#36129, as #24562): unoptimized, every closure and
    // session copy they make held its own slot in `footer`, which sits under the composer on the session page's deepest
    // path (`MainPagesStackTests`). What shows is unchanged.

    @inline(never) func footerSubagent(_ a: Subagent) -> AnyView {
        SubagentFooter(agent: a) {
            if let host { host.leave() } else { view(nil) }
        }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .stackSegment()
    }

    @inline(never) func footerHistory() -> AnyView {
        HistoryReadOnlyComposer {
            invalidateScrollWork()
            editBranches.returnToCurrent()
        }
        .stackSegment()
    }

    var showsArchivedNotice: Bool { session?.isArchivedAgent == true }

    @inline(never) func footerArchived() -> AnyView {
        Group {
            if let session {
                ArchivedAgentNotice(session: session)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.bottom, Theme.Space.s)
            }
        }
        .stackSegment()
    }

    #if DEBUG
    /// The made-up picture `-showComposerPhoto` attaches: a blue square with a white bar, easy to tell in a screenshot.
    static let debugPhoto: UIImage = UIGraphicsImageRenderer(size: CGSize(width: 240, height: 240)).image { c in
        UIColor.systemBlue.setFill()
        c.fill(CGRect(x: 0, y: 0, width: 240, height: 240))
        UIColor.white.setFill()
        c.fill(CGRect(x: 40, y: 104, width: 160, height: 32))
    }

    /// The list's distance from its newest end by its scroll view, for `probe.chat-rows` (-1: none).
    var listGap: Int {
        return pin.measuredNewestGap.map { Int($0.rounded()) } ?? -1
    }

    /// `probe.chat-rows` (`-probes YES`): what the list has and shows, sampled ten times a second (which lines are on
    /// screen is the list's, written as it scrolls and not observed): the chat must not go blank or move by itself.
    var rowsProbe: some View {
        TimelineView(.periodic(from: .now, by: 0.1)) { _ in
            let order = scratch.lines.map(\.id)
            let index = Dictionary(order.enumerated().map { ($1, $0) }, uniquingKeysWith: { a, _ in a })
            let visible = scratch.visibleLines.filter { index[$0] != nil }.sorted { index[$0]! < index[$1]! }
            let lastShown = order.last.map { scratch.drawnLines.contains($0) } ?? false
            // A work line's header by its own report, the one the pin holds it by: the pin moves the list from inside
            // that report, and the line's own geometry callback missed the move. A header kept in place while a reply
            // streamed under it read as moving 56 pt and back, on screenshots identical to the pixel (#1046).
            Color.clear.frame(width: Theme.Size.line, height: Theme.Size.line)
                .screenProbe("chat-rows", page: style == .assistant ? "assistant" : "agents",
                             ChatRowsShown(items: store.items.count, lines: order.count, visible: visible.count, drawn: scratch.drawnLines.count,
                                           top: visible.first, topY: visible.first.flatMap { scratch.workHeadY[$0] ?? scratch.lineY[$0] }.map { Int($0.rounded()) },
                                           newest: scratch.atNewest, follows: follow.follows,
                                           offset: Int(scratch.scrollY.rounded()), content: Int(scratch.contentHeight.rounded()),
                                           frozen: frozen != nil, ids: order.suffix(4).map { String($0.suffix(16)) },
                                           x: Int(scratch.offsetX.rounded()),
                                           near: follow.near, mode: "\(follow.mode)", arrow: arrowShows, gap: Int(scratch.newestGap.rounded()),
                                           dragging: scratch.userDragging, held: pin.holding, blank: scratch.blankLandings,
                                           glideTaps: scratch.glideTaps, jumpMs: scratch.jumpMs, slips: scratch.jumpSlips,
                                           listGap: listGap, lastShown: lastShown, storedRow: position.viewID(type: String.self) != nil,
                                           newestY: scratch.newestLineSpan.flatMap { $0.id == order.last ? Int($0.minY.rounded()) : nil },
                                           startMends: scratch.startMends,
                                           missingRowMends: scratch.missingRowMends))
        }
    }

    #if DEBUG
    /// `probe.unfold` (`-unfoldTrace YES`): what each open and fold cost (`UnfoldTrace`). Drawn instead of
    /// `probe.chat-rows`, whose ten updates a second were frames of their own in what it measures.
    var unfoldProbe: some View {
        Color.clear.frame(width: Theme.Size.line, height: Theme.Size.line)
            .screenProbe("unfold", page: style == .assistant ? "assistant" : "agents", UnfoldTrace.shared.results)
            .onAppear {
                UnfoldTrace.shared.idle(after: 6)
                UnfoldTrace.shared.newestGap = { [weak pin] in pin?.measuredNewestGap }
                UnfoldTrace.shared.riseTop = { [weak pin] in pin?.riseTop }
            }
    }
    #endif

    /// `-showScrollState YES`: where the list is, for UI tests (`ChatFollowTests`). XCUITest's frames of rows in the
    /// flipped list are wrong; the list itself knows which lines are on screen.
    static let scrollProbe = UserDefaults.standard.bool(forKey: "showScrollState") || scrollProbeVisible
    /// `-showScrollState visible`: the same, readable in a screenshot.
    static let scrollProbeVisible = UserDefaults.standard.string(forKey: "showScrollState") == "visible"

    var scrollState: some View {
        TimelineView(.periodic(from: .now, by: 0.5)) { _ in
            let lines = scratch.lines
            let newest = lines.last?.id ?? ""
            let shown = Set(scratch.visibleLines)
            let lastShown = lines.lastIndex { shown.contains($0.id) }.map { lines.count - 1 - $0 } ?? -1
            let detail = if ChatBaseline.lifecycle {
                "top=\(scratch.reading.top ?? "-") checkpoint=\(scratch.checkpointLine ?? "-") restored=\(scratch.restoredLine ?? "-") "
                    + "restoredVisible=\(scratch.restoredLine.map(scratch.drawnLines.contains) == true ? 1 : 0) projections=\(scratch.checkpointProjections) "
                    + "inactive=\(scratch.inactiveTransitions) latest=\(scratch.latestCheckpoints) saved=\(scratch.savedCheckpoints) assistant=\(style == .assistant ? 1 : 0) "
                    + "key=\(key.machineID)/\(key.sessionID)"
            } else {
                (streamScrollFixture?.handoff.summary.label ?? "") + "key=\(key.machineID)/\(key.sessionID)"
            }
            Text(verbatim: "bottom=\(follow.near ? 1 : 0) follows=\(follow.follows ? 1 : 0) mode=\(follow.mode) frozen=\(frozen == nil ? 0 : 1) arrow=\(arrowShows ? 1 : 0) newestShown=\(shown.contains(newest) ? 1 : 0) behind=\(lastShown) items=\(store.items.count) withheld=\(store.items.count - (frozen.map { f in Self.prefixCount(store.items) { ($0.seq, $0.part) <= (f.seq, f.part) } } ?? store.items.count)) \(detail)")
                .font(Theme.Font.label).opacity(Self.scrollProbeVisible ? 1 : 0.01).allowsHitTesting(false)
                .accessibilityIdentifier("chat.scrollState")
        }
    }
    #endif

    /// Keep the newest-edge control out of both the view and accessibility trees when it is absent (#3027).
    @ViewBuilder var arrowLayer: some View {
        ZStack { jumpArrow }
            .animation(scratch.presentationActive && !(layout.reading && Theme.Motion.reduced) ? Theme.Motion.state : nil,
                       value: arrowShows)
    }

    @ViewBuilder var jumpArrow: some View {
        if arrowShows {
            Button(action: jumpToEnd) {
                ThemedIcon(Theme.Icon.down).font(Theme.Font.bodyStrong).scaledFrame(width: Theme.Size.avatar, height: Theme.Size.avatar)
            }
            .accessibilityLabel("Jump to Latest")
            .themedButton()
            .clipShape(.circle)
            #if os(iOS)
            // The finger is taken by a UIKit view over the button, on touch-down: on a phone, a tap on the button
            // while the list still glided did nothing (`JumpArrowTouch`, #3027).
            .overlay { JumpArrowTouch(action: jumpToEnd) }
            #endif
            .padding(Theme.Space.l)
            .transition(layout.reading ? .opacity : .scale.combined(with: .opacity))
        }
    }

    #if os(iOS)
    /// Keep clear feedback above the composer in the footer's measured height, away from the floating top bar.
    @ViewBuilder var directionClearFooter: some View {
        if style == .assistant, viewing == nil, model.assistantLeaders.contains(key.sessionID),
           let action = model.existingChat(key)?.directionClear {
            DirectionClearStatus(action: action)
                .padding(.horizontal, Theme.Space.page)
        }
        if earlierFeedFailed && store.showingEarlierHistory {
            Button("Retry Earlier Cards") { earlierFeedRequest += 1 }
                .background(floatsComposer ? Theme.pageBackground : .clear)
                .tapTargetHeight()
        }
    }
    #endif

    /// Above the assistant's composer (docs/assistant/unified-entry.md): what the conversation's tasks ask, the @ list while
    /// a mention is typed, the action bar (#3393), and the route chip.
    @ViewBuilder var taskFooter: some View {
        let conversation = key.sessionID
        let tasks = TasksStore.shared
        // What waits for the owner, one card at a time behind To Decide (#12831): the conversation's own cards and its tasks'.
        let own = dockCards
        if !mentionOpen {
            QuestionDock(own: own, conversation: conversation, key: key, itemManager: itemManager, room: footerRoom, state: dock, inCall: model.voice?.isLive(on: key) ?? false)
                .environment(\.cardSources, cardSources)
                .task(id: CardSourceInputs(cards: own.map(\.id), count: store.items.count, last: store.items.last?.id)) {
                    if !own.isEmpty { findCardSources() }
                }
                .transition(.opacity)
        }
        // The shell's composer has its @ list right over it and the tasks lead it (`ComposerMentionMenu`); a composer with no
        // list of its own (visionOS's) keeps this one, the same compact list.
        if !usesShellComposer {
            DraftReader(key: key) { typed in
                if let range = TaskMentionList.mention(in: typed) {
                    TaskMentionList(conversation: conversation, key: key, itemManager: itemManager, query: String(typed[range].dropFirst())) { todo in
                        withAnimation(Theme.Motion.state) {
                            var draft = model.drafts[key] ?? ""
                            draft.removeSubrange(range)
                            model.drafts[key] = draft
                            tasks.routes[conversation] = todo.id
                        }
                    }
                }
            }
        }
        // Out of the way of a voice call (docs/assistant/voice.md 6.2「During call」), back when it ends.
        HiddenDuringCall(key: key) {
            // Needs You (always visible), In Progress and neutral Wrap Up in one row (#3393, #16165); Finished opens
            // from the tray header instead of staying persistent on the collapsed bar.
            if !NativeTemplateStore.shared.plainMainChat || layout.reading {
                // It steps aside with the cards while the @ list is open: above the keyboard they do not fit together.
                if !mentionOpen {
                    let assistantSteer: Bool? = if status.isActive, let s = session, s.steersQueue {
                        model.followUpPreference(for: s) ?? false
                    } else {
                        nil
                    }
                    AssistantActionBar(
                        conversation: conversation,
                        key: key,
                        itemManager: itemManager,
                        computer: computerActivity,
                        dock: dock,
                        dockOwn: own,
                        steerMode: assistantSteer,
                        onToggleSteer: assistantSteer == nil ? nil : {
                            guard let current = assistantSteer else { return }
                            Haptics.tap()
                            Task { await model.setInterjectBackground(!current) }
                        },
                        composerTyping: composerTyping
                    )
                    .transition(.opacity)
                }
                // When using `ShellComposerBar`, task routing lives in `ComposerTopSlot` fused to the composer's top edge.
                if !usesShellComposer { RouteChip(conversation: conversation) }
            }
        }
    }

    /// The conversation's own cards as the assistant's pager takes them (#12831).
    var dockCards: [DockCard] {
        pendingCards.map { DockCard(interaction: $0.interaction, enabled: $0.enabled, localOnly: $0.localOnly, blocked: $0.blocked, from: $0.from) }
    }

    /// The assistant's pager holds the conversation's own cards (#12831): the stack under the entries is only an Agent's.
    var cardsDocked: Bool {
        ConversationEssentialControls.decisionHost(
            hasPendingDecisions: true,
            viewingHistory: viewing != nil,
            isAssistant: style == .assistant
        ) == .assistant
    }

    /// The agent's pending cards, and in DEBUG the sample ones the screenshot switches add (`-showSampleQuestion YES`…).
    var pendingCards: [PendingCards.Card] {
        let parentPage = style == .dev && host == nil
        var cards = model.interactions(for: key).compactMap { ix -> PendingCards.Card? in
            // A stopped Agent's work card stays open for putting it off or dismissing it, which send the Agent nothing (#6839).
            let answerable = model.canAnswer(ix)
            let localOnly = !answerable && ix.isManagerWork
            let blocked = answerable ? nil : model.answerBlock(ix)
            let enabled = answerable || localOnly || blocked == nil
            // A side session's card (#7944), here by its `folded_under` as every folded child's: "From Side Session ·
            // <title>", and not while that side's own page is the one shown, which has it.
            if parentPage, ix.sessionKey != key, let side = model.sideChat(of: ix) {
                guard side != sideUI.shown else { return nil }
                return PendingCards.Card(
                    interaction: ix, enabled: enabled, localOnly: localOnly, blocked: blocked,
                    from: Self.sideCardSource(side, ix, model))
            }
            if style == .assistant, ix.sessionKey != key,
               ix.isConversationReplyFallback || model.session(ix.sessionKey)?.assistant == true {
                return PendingCards.Card(
                    interaction: ix, enabled: enabled, localOnly: localOnly, blocked: blocked,
                    from: Self.conversationCardSource(ix, model))
            }
            return PendingCards.Card(interaction: ix, enabled: enabled, localOnly: localOnly, blocked: blocked)
        }
        // A card answered in a terminal dialog of several questions stays, greyed, until the next one comes (#2970).
        if let move = model.screenMoves[key], !cards.contains(where: { $0.interaction.kind == .screen }) {
            cards.append(PendingCards.Card(interaction: move.card, enabled: false))
        }
        #if DEBUG
        let samples: [(String, (SessionKey) -> Interaction?)] = [
            ("showSampleQuestion", Interaction.sampleQuestion), ("showSampleScreen", Interaction.sampleScreen),
            ("showSamplePermission", Interaction.samplePermission), ("showSampleCodexApproval", Interaction.sampleCodexApproval),
            ("showSampleCodexQuestion", Interaction.sampleCodexQuestion),
            ("showSampleMarkdownPermission", Interaction.sampleMarkdownPermission), ("showSampleRawScreen", Interaction.sampleRawScreen),
        ]
        for (flag, sample) in samples where UserDefaults.standard.bool(forKey: flag) {
            if let ix = sample(key) { cards.append(PendingCards.Card(interaction: ix, enabled: true)) }
        }
        // `-showSampleStoppedWork YES`: a manager work card on an Agent that has stopped (#6839).
        if UserDefaults.standard.bool(forKey: "showSampleStoppedWork"), let ix = Interaction.sampleStoppedWork(key) {
            cards.append(PendingCards.Card(interaction: ix, enabled: true, localOnly: true))
        }
        // `-showVoiceSample asking|approval|plan_feedback`: the card the voice asks about or points to.
        cards += (model.voice?.sampleCards(key) ?? []).map { PendingCards.Card(interaction: $0, enabled: true) }
        // `-showSideSessions …`: the sample side's question, in its own chat and in its parent's.
        if let parent = model.sideParent(of: key), let ix = SideSessionSamples.card(for: key, parent: parent) {
            cards.append(PendingCards.Card(interaction: ix, enabled: true))
        }
        for row in sides.rows where row.key != sideUI.shown {
            if let ix = SideSessionSamples.card(for: row.key, parent: key) {
                cards.append(PendingCards.Card(interaction: ix, enabled: true, from: Self.sideCardSource(row.key, ix, model)))
            }
        }
        #endif
        return cards
    }

    /// "From Side Session · <its title>": the line a side session's card carries in its parent's chat (#7944).
    static func sideCardSource(_ side: SessionKey, _ ix: Interaction, _ model: AppModel) -> String {
        let title = model.session(side)?.displayTitle ?? ix.sessionTitle ?? ""
        return String(localized: "From Side Session · \(title)")
    }

    /// "From conversation “<title>”": the line a cross-conversation card carries when folded under Main.
    static func conversationCardSource(_ ix: Interaction, _ model: AppModel) -> String? {
        let title = (model.session(ix.sessionKey)?.displayTitle ?? ix.sessionTitle ?? "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !title.isEmpty else { return nil }
        return String(localized: "From conversation “\(title)” [Message Source]")
    }

    /// The conversation the post-resolution entry points at: another one, still needing you, not muted or quiet (#4348).
    /// `pendingCards.isEmpty` is the display-side half of "a new card takes the entry back": it is evaluated on every
    /// render, so a card that arrives while mainFooter is removed (viewing a subagent transcript) still hides the strip
    /// when the footer comes back — the onChange observer is not attached then to clear offeredNext.
    var nextNeedsYouSession: Session? {
        guard pendingCards.isEmpty, let k = offeredNext, k != key, let s = model.session(k), s.state == .needsYou,
              !model.isMuted(s), !model.isQuiet(s) else { return nil }
        return s
    }

    /// Opens it: another agent in place (like the sibling menu), anything else through the model.
    func openNext(_ s: Session) {
        offeredNext = nil
        if style == .dev, !s.assistant { switchTo(s.key) } else { Haptics.tap(); model.open(s.key) }
    }

    /// Keep the pill and its backdrop in sync when the plan row scrolls into view or a question arrives.
    var footerPlan: ChatPlan? {
        guard viewing == nil, let plan = latestPlan, visiblePlanCallID != plan.callID,
              pendingCards.isEmpty || !ScreenStepsLogic.enabled else { return nil }
        return plan
    }

    @inline(never) func buildMainFooter() -> AnyView {
            mainFooter.stackSegment()
    }

    var mainFooter: some View {
            let column = VStack(alignment: .leading, spacing: 0) {
                // Read once (#36129): unoptimized, every read of `session` kept its own copy of the whole row on the
                // column's stack, and the column read it about twenty times.
                let session = self.session
                // Kept outside the spaced inner stack so an empty action bar (0 non-zero chips or hidden while typing)
                // contributes strictly 0 pt height and zero extra gap above the composer.
                if style == .assistant, viewing == nil { footerTasks() }
                VStack(alignment: .leading, spacing: composerTyping ? Theme.Space.xs : Theme.Space.s) {
                // An agent operating a Mac (its own Cua Driver): with its running work, over the box (#1343).
                if style == .dev, viewing == nil, ModuleViews.any(.chatFooter, .init(from: key, activity: computerActivity)) {
                    footerModules()
                }
                if !cardsDocked, !pendingCards.isEmpty, !mentionOpen { footerPendingCards() }
                // The latest question the assistant answered here (#544), until put away; Session Info lists them all.
                if let answered = model.delegated(for: key).last {
                    footerDelegated(answered)
                }
                // The last card was answered: one low-key entry to the next conversation that needs you (#4348).
                if let next = nextNeedsYouSession { footerNextNeedsYou(next) }
                let assistantTopSlot = style == .assistant && viewing == nil && usesShellComposer && session?.isStopped != true
                if !assistantTopSlot {
                    let queued = session?.queued ?? []
                    let sending = pendingPlacement.strip
                    if !queued.isEmpty || !sending.isEmpty, style == .dev || session?.assistant == true {
                        footerQueueStrip(session, queued: queued, sending: sending)
                    }
                }
                // The newest plan while its line is out of view (#5602): which step of how many; tap, the whole plan.
                // Folded while a card asks something (#2970): it sat over the card's buttons.
                if let plan = footerPlan {
                    footerPlanPill(plan)
                }
                // The assistant takes modes on Codex too (the node maps them to Codex's sandbox / approvals); a Codex thread
                // on its app-server takes its effort alone (setsEffortOnly).
                // In the shell the modes are in the composer's model menu (ShellComposerBar, #1091).
                if showsFooterModeBar() { footerModeBar() }
                let autoResumeStopped = session?.isStopped == true && canAutoResumeStopped()
                if let s = session, s.isStopped, !autoResumeStopped {
                    footerStoppedBar(s)
                } else if session?.isTerminalOnly == true {
                    // No reader for its conversation here: the terminal is the view, one tap instead of title › ⋯ › Terminal (#6170).
                    footerTerminalOnlyBar()
                } else if let s = session, !s.canSend, !autoResumeStopped, let reason = s.sourceSubtitle {
                    footerSourceReason(s, reason)
                } else if session == nil, let reason = model.missingSessionReason(key) {
                    // Opened outside the current manager's filtered list and the hub could not supply the row (#8748).
                    footerMissingReason(reason)
                }
                if session?.isStopped != true || autoResumeStopped { // a stopped Agent that cannot auto-resume takes no messages (#4754)
                    if autoResumeStopped {
                        footerStoppedResumeStatus()
                    }
                    if viewing == nil, let stalledSince = session?.backgroundCommandStallSince {
                        footerStallLine(stalledSince)
                    }
                    footerComposer()
                }
                }
            }
            return AnyView(column.frame(maxWidth: .infinity, alignment: .leading))
            .padding(.horizontal, layout.reading ? Theme.PhoneChats.inset : Theme.Space.m)
            .padding(.bottom, DuoExpandedBottomLayout.chatFooterBottomPadding(
                duoLandscapeClearance: duoLandscapeBottomClearance,
                composerTyping: composerTyping && !layout.reading
            ))
            .animation(Theme.Motion.standard, value: status)
            .animation(Theme.Motion.standard, value: model.interactions(for: key).map(\.id))
            // The last card answered: offer the next conversation that needs you; a new card takes the entry back (#4348).
            // Key and ids are one observed value: on an in-place chat switch the ids flip for a different conversation,
            // and SwiftUI does not order this against onChange(of: key), so a cross-key change is ignored here on purpose.
            .onChange(of: NextNeedsYouTrigger(key: key, ids: model.interactions(for: key).map(\.id))) { old, new in
                guard new.key == old.key else { return } // a different chat shown in place: onChange(of: key) clears it
                if new.ids.isEmpty, !old.ids.isEmpty {
                    offeredNext = NextNeedsYou.next(after: key, in: model.sessionsNow,
                                                    muted: { model.isMuted($0) || model.isQuiet($0) })
                } else if !new.ids.isEmpty {
                    offeredNext = nil
                }
            }
            .background {
                DraftEmptyWatcher(key: key) { empty in
                    if !empty, let recap = pendingRecap { dismissRecap(recap) } // typing closes it
                }
            }
    }

    // The footer's items that make closures, each in a function of its own (#24562): unoptimized, every closure made
    // in `mainFooter`'s column held a copy of this view on the stack, and the column's builder reserved over 300 KB,
    // which took the session page past its budget (`MainPagesStackTests`). What shows, and in which order, is unchanged.

    @inline(never) func footerTasks() -> AnyView {
        taskFooter.stackSegment()
    }

    @inline(never) func footerModules() -> AnyView {
        ModuleViews(place: .chatFooter, context: .init(from: key, activity: computerActivity))
            .frame(maxWidth: .infinity, alignment: .leading)
            .stackSegment()
    }

    @inline(never) func footerDelegated(_ answered: DelegatedAnswer) -> AnyView {
        DelegatedCard(answer: answered).stackSegment()
    }

    @inline(never) func footerStallLine(_ since: Date) -> AnyView {
        BackgroundStallLine(since: since)
            .background(floatsComposer ? Theme.pageBackground : .clear)
            .frame(maxWidth: .infinity, alignment: .leading)
            .stackSegment()
    }

    @inline(never) func footerMissingReason(_ reason: String) -> AnyView {
        Text(reason).font(Theme.Font.caption).foregroundStyle(.secondary)
            .background(floatsComposer ? Theme.pageBackground : .clear)
            .frame(maxWidth: .infinity, alignment: .leading)
            .stackSegment()
    }

    @inline(never) func footerPendingCards() -> AnyView {
        PendingCards(cards: pendingCards, room: footerRoom)
            .stackSegment() // keep the deepest card subtree out of the page's opaque view chain (#15274)
            .environment(\.cardSources, cardSources)
            .task(id: CardSourceInputs(cards: pendingCards.map(\.id), count: store.items.count, last: store.items.last?.id)) {
                findCardSources()
            }
            .stackSegment()
    }

    @inline(never) func footerNextNeedsYou(_ next: Session) -> AnyView {
        NextNeedsYouStrip(title: next.assistant ? (next.title.isEmpty ? model.assistantShownName : next.title) : next.displayTitle(preferTab: model.prefersHerdrTabName(for: next))) {
            openNext(next)
        }
        .stackSegment()
    }

    @inline(never) func footerPlanPill(_ plan: ChatPlan) -> AnyView {
        PlanPill(plan: plan) { planOpen = true }.stackSegment()
    }

    @inline(never) func footerModeBar() -> AnyView {
        SessionModeBar(key: key, session: session, pick: requestMode)
            .padding(.leading, Theme.Space.xs)
            .stackSegment()
    }

    @inline(never) func showsFooterModeBar() -> Bool {
        guard viewing == nil, !usesShellComposer else { return false }
        guard let s = session else { return false }
        if s.canSend {
            #if canImport(PersonaAgentSwitch)
            let canSwitchBar = AgentSwitchAdapter.isEligible(s, hubFeatures: model.features(key.group))
            #else
            let canSwitchBar = false
            #endif
            return s.canChangeModes || s.setsEffortOnly || canSwitchBar
        }
        return model.canEditStoppedClaudeModes(s, readOnly: backgroundActivity || editBranches.viewingHistory)
    }

    @inline(never) func canAutoResumeStopped() -> Bool {
        #if os(iOS)
        return model.canAutoResumeStoppedAgent(key, readOnly: viewing != nil || backgroundActivity || editBranches.viewingHistory)
        #else
        return false
        #endif
    }

    @inline(never) func footerStoppedResumeStatus() -> AnyView {
        StoppedAgentResumeStatusNote(key: key).stackSegment()
    }

    @inline(never) func footerStoppedBar(_ s: Session) -> AnyView {
        Group {
            #if os(iOS)
            StoppedAgentBar(session: s, coordinator: takeoverCoordinator, openTerminal: openTerminal, resume: resumeHere) { adopted in
                model.adopt(adopted)
                switchTo(adopted.key)
            } // Resume here opens the terminal page and resumes there (#5521)
            #else
            StoppedAgentBar(openTerminal: openTerminal) // read-only: its terminal page has the shell and Resume (#4754)
            #endif
        }
        .stackSegment()
    }

    @inline(never) func footerTerminalOnlyBar() -> AnyView {
        TerminalOnlyBar(openTerminal: openTerminal).stackSegment()
    }

    @inline(never) func footerSourceReason(_ s: Session, _ reason: String) -> AnyView {
        Group {
            #if os(iOS)
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .center, spacing: Theme.Space.s) {
                    Text(reason).foregroundStyle(.secondary).lineLimit(2)
                        .background(floatsComposer ? Theme.pageBackground : .clear)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    CodexTakeoverControl(session: s, coordinator: takeoverCoordinator) { adopted in
                        model.adopt(adopted)
                        switchTo(adopted.key)
                    }
                }
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text(reason).foregroundStyle(.secondary)
                        .background(floatsComposer ? Theme.pageBackground : .clear)
                    CodexTakeoverControl(session: s, coordinator: takeoverCoordinator) { adopted in
                        model.adopt(adopted)
                        switchTo(adopted.key)
                    }
                }
            }
            .font(Theme.Font.caption).frame(maxWidth: .infinity, alignment: .leading)
            #else
            Text(reason).font(Theme.Font.caption).foregroundStyle(.secondary).frame(maxWidth: .infinity, alignment: .leading)
            #endif
        }
        .stackSegment()
    }

    @inline(never) func footerQueueStrip(_ session: Session?, queued: [String], sending: [PendingMessage]) -> AnyView {
        QueueStrip(key: key, queued: queued, own: session?.ownQueuedCount ?? queued.count,
                   unconfirmed: session?.unconfirmedQueuedPositions ?? [], sending: sending,
                   photoMarks: model.chat(key).queuePhotoMarks,
                   sendsNow: session?.steersQueue == true, reorders: session?.reordersQueue == true,
                   edits: session?.canEditQueue == true,
                   canDeliverRelays: viewing == nil && model.canDeliverQueuedRelays(key),
                   persona: session?.assistant == true ? model.assistantShownName : nil,
                   agentName: session?.agentLabel ?? "Claude")
            .stackSegment()
    }

    /// The composer with its page's modifiers. What reaches deep into the model (`openAssistantModel` reads the
    /// assistant's config) is read first; the composer and its closures, each holding a copy of this view on an
    /// unoptimized stack, are made after in a frame of their own, so the two no longer add up (#36129).
    @inline(never) func footerComposer() -> AnyView {
        let openModel = openAssistantModel
        return AnyView(composerField(openAssistantModel: openModel)
            // The shell's expanding field stays in the page's layout graph; so does BeautifulUI's prompt bar,
            // whose menus hang above it: an island's hosting view takes no touches outside its bounds.
            .layoutIsland(enabled: !usesShellComposer && StyleSpec.current.components != .beautiful)
            .environment(\.phoneChatComposer, layout.reading && shellChat && viewing == nil && session?.inSpace != true)
            // The page's height for the @ list, which takes at most 40% of it (the object, read only by the open list).
            .environment(\.mentionRoom, footerRoom)
            .onPreferenceChange(MentionMenuOpen.self) { open in
                guard open != mentionOpen else { return }
                withAnimation(Theme.Motion.standard) { mentionOpen = open }
            })
    }

    @inline(never) func composerField(openAssistantModel: (() -> Void)?) -> Composer {
        var composer = Composer(key: key, status: status, placeholder: style == .assistant ? String(localized: "Ask \(model.assistantShownName)…") : String(localized: "Message \(session?.agentLabel ?? "Claude") [Chat View c6f021]"),
                                covered: link != nil, assistantChrome: style == .assistant && viewing == nil, itemManager: itemManager,
                                onCleared: { switchTo($0) }, onOpenSession: { switchTo($0) }, onFocus: { focused in
                                    composerTyping = focused
                                    #if os(iOS)
                                    if !focused { settleCompactFloatingIfIdle() }
                                    #endif
                                }, pickMode: { requestMode($0) },
                                openAssistantModel: openAssistantModel, pickAgyAccount: { account in
                                    exhaustedAccount = account
                                    showAssistantModel = true
                                })
        #if os(iOS)
        composer.floatingController = compactFloatingActive ? floatingChrome : nil
        #endif
        return composer
    }

    /// The agent's "while you were away" recap shown open, while it is the newest thing in the chat and has not been
    /// closed (a tap, or starting to type). It is the chat's last line, in the flow with the agent's words (#1360: above
    /// the composer it covered the end of the reply): `recapInFlow`; closed, it is the one-line marker again.
    var pendingRecap: Item? {
        guard style == .dev, case .row(.recap(let i))? = model.chat(key).blocks.last else { return nil }
        return closedRecap == i.id ? nil : i
    }

    @StoredValue("closedRecaps") var closedRecapsData = Data()
    var closedRecap: String? {
        (try? JSONDecoder().decode([String: String].self, from: closedRecapsData))?[key.machineID + "/" + key.sessionID]
    }

    /// The open recap's line: the earlier recaps folded with it as their chip, then the newest in full.
    func recapInFlow(_ open: ChatLines.OpenRecap) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if !open.earlier.isEmpty { RecapCard(items: open.earlier) }
            RecapStrip(item: open.newest) { dismissRecap(open.newest, line: open.line) }
        }
        .transition(.opacity)
        .chatPinned("recap-" + open.line)
    }

    /// Closes the open recap; tapped (`line`: its line), the line stays where it is in the chat, the marker it folds to
    /// in its place (#3757).
    func dismissRecap(_ recap: Item, line: String? = nil) {
        var all = (try? JSONDecoder().decode([String: String].self, from: closedRecapsData)) ?? [:]
        all[key.machineID + "/" + key.sessionID] = recap.id
        if all.count > 300 { all = Dictionary(uniqueKeysWithValues: all.suffix(200).map { ($0.key, $0.value) }) }
        let close = { closedRecapsData = (try? JSONEncoder().encode(all)) ?? Data() }
        if let line { toggleInPlace(pin, "recap-" + line, animation: Theme.Motion.standard, closing: true, close) } else { withAnimation(Theme.Motion.standard, close) }
    }

    /// Switches the chat to a subagent (nil: back to the main agent); its transcript streams like a session's.
    func view(_ agent: Subagent?) {
        guard agent?.id != viewing?.id else { return }
        invalidateScrollWork()
        entry = nil
        Haptics.tap()
        if viewing != nil { model.unsubscribe(shownKey, by: owner) }
        withAnimation(Theme.Motion.standard) { viewing = agent }
        menu.shows(key, viewing: agent, readOnly: backgroundActivity)
        if agent != nil { model.subscribe(shownKey, by: owner) }
        setFollow { $0.follow() }
        frozen = nil
        scrollToEnd()
    }

    /// The list's rows, newest first: apart from `chatScroll`, which as one expression Swift 6.2 could not type-check in time.
    func chatRows(store: ChatStore, lines: [ChatLine], pending: [PendingMessage],
                          questionLayout: ChatQuestionReadLayout?) -> some View {
        let rows = store.rows
        let newestID = lines.last?.id
        return LazyVStack(alignment: .leading, spacing: layout.rowSpacing) {
            // Newest first (the list is drawn upside down): the end sentinel, live text, unsent messages, lines (a failed
            // message among them, before the first line written after it).
            // It takes no room: past it come only the rows' spacing and the list's room at its end (`endRoom`).
            Color.clear
                .frame(height: Theme.Size.line)
                .padding(.bottom, -Theme.Size.line)
                .onGeometryChange(for: CGFloat.self, of: { $0.frame(in: .named(ChatPin.space)).minY }) { y in startPlaced(at: y) }
                .id(Self.bottomID)
            if !editBranches.viewingHistory, let tail = branchProjection.tailDisclosure, let firstBranch = store.tailBranches.first {
                RewoundTailRow(count: tail.count) {
                    invalidateScrollWork()
                    editBranches.openTailBranch(firstBranch, key: shownKey, model: model)
                }
                .flippedBack()
                .id("rewound-tail-disclosure")
            }
            if !editBranches.viewingHistory, viewing == nil, !backgroundActivity, pending.isEmpty {
                RewindStuckTurn(key: key, menu: menu)
            }
            // A voice call's captions, the thread's last rows while it is bound here (docs/assistant/voice.md 6.2): they read the
            // call themselves; the page only asks whether one is bound.
            if viewing == nil, !editBranches.viewingHistory, let voice = model.voice, voice.isBound(to: key) {
                voice.threadTail(key: key, held: frozen != nil)
                    .flippedBack()
                    .id("voice-tail")
            }
            if let err = store.error, !store.shouldShowItemsLoadError {
                Label(err, systemImage: Theme.Icon.error).font(Theme.Font.label).foregroundStyle(Theme.danger).flippedBack()
            }
            // Sent from here, not in the transcript yet (ones Claude queued show in the queue strip instead). One that
            // failed with messages sent after it sits before the first of them, among the lines below (#6023). While
            // history is read (`Frozen`) each stays where it was drawn when the freeze began: nothing moves under the
            // reader then (#1243). Live, pending, undelivered, and saved rows share one flat `ForEach` and String IDs.
            // A reply can replace live text with several saved parts while the sentinel and the rest of the stack
            // keep their identities. An unsent bubble can enter the same stack above a long reply (#22618).
            let activePending = editBranches.viewingHistory ? [] : pending
            let placed = frozen.map { f in
                ChatLines.placeFrozen(lines, activePending.filter { f.pending.contains(ChatLines.frozenKey($0)) }, at: f.failedAt)
            }
                ?? ChatLines.placeFailed(lines, activePending, writtenAt: store.writtenAt)
            let kept = editBranches.viewingHistory ? [] : keptUndelivered
            let placedUndelivered = frozen.map { f in
                ChatLines.placeFrozenUndelivered(lines, kept, at: f.undeliveredAt)
            }
                ?? ChatLines.placeUndelivered(lines, kept, writtenAt: store.writtenAt)
            let stackRows = ChatLines.stackRows(lines: lines, placed: placed, undelivered: placedUndelivered,
                                               leading: transientRows(lines: lines, pending: pending), liveBefore: scratch.liveReplyBefore)
            let beforeNewestID = ChatLines.rowBeforeNewestID(in: stackRows, newestLineID: newestID)
            let _ = {
                scratch.stackRows = stackRows
                scratch.beforeNewestID = beforeNewestID
            }()
            // Every message, timer line, tool count and answer is its own lazy row (a running turn can hold
            // hundreds of steps; one stack of them froze the page).
            let openRecap = ChatLines.openRecap(lines, pending: viewing == nil ? pendingRecap : nil)
            ForEach(stackRows) { row in
                stackRowView(row, openRecap: openRecap, newestID: newestID, beforeNewestID: beforeNewestID,
                             questionLayout: questionLayout)
            }
            // The first message of a conversation, not in the transcript yet: its day over it, as the new-conversation
            // page drew it (`FirstMessagePending`) and the transcript's lines will (#1911).
            if style == .assistant, lines.isEmpty, !pending.isEmpty { DayLine(date: .now).flippedBack() }
            switch ChatLines.placeholder(lines: lines, hasTranscript: !backgroundActivity && (!rows.isEmpty || !store.tailBranches.isEmpty || editBranches.viewingHistory),
                                         hasPending: !kept.isEmpty || !pending.isEmpty || !store.pending.isEmpty || !store.arriving.isEmpty,
                                         hasLiveText: hasLiveTail,
                                         loadedOnce: store.blocksWindow.loadedOnce || store.blocksWindow.anchored, historyNotFound: store.historyNotFound) {
            case .loading:
                ChatSkeleton().flippedBack().accessibilityIdentifier("chat-loading-placeholder")
            case .empty:
                if backgroundActivity {
                    EmptyStateView(symbol: Theme.Icon.recent, title: String(localized: "No background activity"),
                                   message: String(localized: "Completed quiet rounds stay here for you to inspect."))
                        .flippedBack().accessibilityIdentifier("background-activity-empty")
                } else if model.session(key)?.isStopped == true, !canAutoResumeStopped() { // read-only (#4754): nothing to start from here
                    EmptyStateView(symbol: Theme.Icon.conversation, title: String(localized: "No messages"),
                                   message: String(localized: "This Agent stopped before it left any messages."))
                        .flippedBack().accessibilityIdentifier("chat-empty-placeholder")
                } else if model.session(key)?.awaitingFirstMessage == true {
                    // A Codex opened with no first message (docs/integrations/codex.md「Standalone TUI takeover」):
                    // it waits for one, sent from here or typed in its terminal. Said once, here, as the web's note.
                    let computer = model.machine(key.machineRef)?.title ?? key.machineID
                    EmptyStateView(symbol: Theme.Icon.conversation, title: String(localized: "No messages yet"),
                                   message: String(localized: "Codex is open on \(computer). Send its first message below, or type it in its terminal."))
                        .flippedBack().accessibilityIdentifier("chat.codexWaiting")
                } else {
                    EmptyStateView(symbol: Theme.Icon.conversation, title: String(localized: "No messages yet"), message: String(localized: "Send a message to get started."))
                        .flippedBack().accessibilityIdentifier("chat-empty-placeholder")
                }
            case .none: EmptyView()
            }
            #if canImport(PersonaAgentSwitch)
            let nextEngineWindow = scratch.nextEngineWindow
            let hasLoadingEarlierLeg = nextEngineWindow != nil
                && nextEngineWindow?.session.sessionID.rawValue != shownKey.sessionID
                && !engineHistory.isFailed(nextEngineWindow!.session.sessionID.rawValue)
            let earlierLegTaskKey = nextEngineWindow.map { "\($0.index):\($0.session.sessionID.rawValue):\(engineHistory.version)" } ?? ""
            #else
            let hasLoadingEarlierLeg = false
            let earlierLegTaskKey = ""
            #endif
            if store.hasMore || hasLoadingEarlierLeg || (store.showingEarlierHistory && store.earlierBefore != nil) {
                // Reaching the far (oldest) end loads the page before it — only once the user has dragged the list.
                ProgressView()
                    .controlSize(.small)
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, Theme.Space.sm)
                    .task(id: "\(rows.first?.id ?? "")|\(store.earlierBefore ?? 0)|\(earlierLegTaskKey)|\(userScrolled)") {
                        guard userScrolled else { return }
                        if store.hasMore {
                            guard scratch.olderPaging.begin(hasMore: store.hasMore, loading: store.isLoadingOlder) else { return }
                            defer { scratch.olderPaging.finish() }
                            await model.loadOlder(shownKey, turns: Self.olderPageTurns(for: lines))
                        } else if store.showingEarlierHistory && store.earlierBefore != nil {
                            await model.loadOlder(shownKey, turns: Self.olderPageTurns(for: lines))
                        } else {
                            #if canImport(PersonaAgentSwitch)
                            if let next = scratch.nextEngineWindow,
                               next.session.sessionID.rawValue != shownKey.sessionID,
                               !engineHistory.isFailed(next.session.sessionID.rawValue) {
                                await engineHistory.loadNext(window: next, machineRef: shownKey.machineRef, api: model.api(shownKey.group))
                            }
                            #endif
                        }
                    }
            }
            #if os(iOS)
            if style == .assistant, viewing == nil, store.clearFloorSeq != nil,
               !store.hasMore, !store.showingEarlierHistory {
                if store.isLoadingOlder {
                    ProgressView().frame(maxWidth: .infinity).flippedBack()
                } else {
                    Button("Show Earlier History") { earlierHistoryRequest += 1 }
                        .tapTargetHeight()
                        .frame(maxWidth: .infinity)
                        .flippedBack()
                        .accessibilityIdentifier("direction.history.earlier")
                }
            }
            #endif
        }
        .scrollTargetLayout()
        .coordinateSpace(.named(ChatPin.space))
        .background { ChatPin.Finder(pin: pin) }
    }

    var assistantRetryLabel: String? {
        !backgroundActivity && isAssistantConversation ? model.liveRetry(shownKey)?.attemptText : nil
    }

    func transientRows(lines: [ChatLine], pending: [PendingMessage]) -> [ChatStackRow] {
        guard !editBranches.viewingHistory else { return [] }
        var rows: [ChatStackRow] = []
        let retry = frozen == nil ? assistantRetryLabel : nil
        if hasLiveTail, retry == nil || !showsMinimalReplyProgress,
           !ChatLines.hidesLiveSupervision(lines, open: openSupervision, openAll: Self.debugOpenSupervision) {
            rows.append(.live)
        }
        if let retry {
            if let row = ChatStackRow.standaloneRetry(retry, lines: lines) { rows.append(row) }
            return rows
        }
        // Before the turn is running, keep feedback in the same list as the work line that will replace it.
        if frozen == nil {
            if let phase = sendPhase, phase == .sending || liveTurnID == nil || scratch.linesKey?.processLayout?.shows(.workSteps) == false {
                rows.append(.sendFeedback(phase))
            } else if startingTurn(pending) {
                rows.append(.startingTurn)
            }
        }
        return rows
    }

    /// One direct row inside the flipped transcript `LazyVStack`. Split out of `chatRows` to keep `chatRows` small
    /// for Swift type-checking and Debug stack depth (`MainPagesStackTests`).
    @ViewBuilder func stackRowView(
        _ row: ChatStackRow,
        openRecap: ChatLines.OpenRecap?,
        newestID: String?,
        beforeNewestID: String?,
        questionLayout: ChatQuestionReadLayout?
    ) -> some View {
        switch row {
        case .live:
            if showsMinimalReplyProgress {
                TypingIndicator(text: String(localized: "Working…"), compact: true)
                    .accessibilityIdentifier("assistant-reply-progress")
                    .flippedBack()
            } else {
                ChatLiveText(store: store, held: frozen?.text, hidesBotmuxSentinel: isBotmuxSession && botmuxMode == .decoded)
            }
        case .retry(let label):
            TypingIndicator(text: label, compact: minimalReplies)
                .minimumScaleFactor(0.5)
                .flippedBack()
        case .sendFeedback(let phase):
            TypingIndicator(text: phase.label)
                .flippedBack()
                #if DEBUG
                .onAppear { store.traceSendFeedback(phase) }
                .onChange(of: phase) { _, phase in store.traceSendFeedback(phase) }
                #endif
        case .startingTurn:
            TypingIndicator(text: String(localized: "\(style == .assistant ? model.assistantShownName : (session?.agentLabel ?? "Claude")) is getting ready…"))
                .flippedBack()
        case .pending(let msg):
            pendingBubble(msg)
                #if os(iOS)
                .allowsHitTesting(!pick.on) // not sent yet: never picked, and quiet while selecting
                #endif
                .background {
                    if row.id == beforeNewestID {
                        rowSpanProbe(id: row.id, onSpan: beforeNewestPlaced)
                    }
                }
        case .undelivered(let m):
            undeliveredBubble(m)
                #if os(iOS)
                .allowsHitTesting(!pick.on) // not sent yet: never picked, and quiet while selecting
                #endif
                .background {
                    if row.id == beforeNewestID {
                        rowSpanProbe(id: row.id, onSpan: beforeNewestPlaced)
                    }
                }
        case .line(let line):
            Group {
                if let openRecap, openRecap.line == line.id {
                    recapInFlow(openRecap)
                } else if let slice = line.processSlice, let owner = line.processParentID {
                    lineView(line)
                        .padding(.leading, WorkCardSlice.contentLeading(typeSize))
                        .padding(.trailing, WorkCardSlice.inset)
                        .workStepSlice(slice)
                        .unfolding(stepUnfolding(owner))
                } else {
                    lineView(line)
                }
            }
                .transformEnvironment(\.openFold) { open in
                    guard let parent = line.backgroundFoldParentID else { return }
                    open = { [model, shownKey] inner in
                        if !(await model.expandBackgroundInnerFold(shownKey, parentID: parent, fold: inner)) {
                            throw CancellationError()
                        }
                    }
                }
                #if os(iOS)
                .pickable(Self.pickBar(line), mark: Self.pickMark(line), pick: pick, selecting: pick.on, refused: pickRefused)
                #endif
                .background { if let flash = quoteFlash, flash.line == line.id { QuoteFlash(hold: flash.hold).id(flash.id) } }
                .flippedBack()
                .debugLineY(line.id, scratch)
                #if DEBUG
                .background {
                    if let fixture = streamScrollFixture { ScrollTrace.RowProbe(handoff: fixture.handoff, id: line.id) }
                }
                #endif
                // In the list's content, which scrolling does not change: reported only on the newest line when laid out.
                .background {
                    if line.id == newestID {
                        rowSpanProbe(id: line.id, onSpan: newestPlaced)
                    }
                }
                #if os(iOS)
                .background {
                    if let questionLayout, let part = line.questionReadPart {
                        ChatQuestionReadBounds(layout: questionLayout, id: line.id, part: part)
                    }
                }
                #endif
                .landingFrame(line.id == landing, scratch)
                .zIndex(menu.selected != nil && line.holds(menu.selected) ? 1 : 0)
        }
    }

    /// Zero-draw content-space span observer placed in a row's `.background` so only boundary rows (`newestID` and
    /// `beforeNewestID`) observe layout geometry without altering the row's structural identity.
    func rowSpanProbe(id: String, onSpan: @escaping (ChatRowSpan) -> Void) -> some View {
        Color.clear
            .onGeometryChange(for: ChatRowSpan.self, of: { g in
                let f = g.frame(in: .named(ChatPin.space))
                return ChatRowSpan(id: id, minY: f.minY, maxY: f.maxY)
            }) { span in
                onSpan(span)
            }
    }

    /// A message sent from here, not in the transcript yet: its bubble with Retry / Discard when it failed.
    func pendingBubble(_ msg: PendingMessage) -> some View {
        PendingBubble(
            msg: msg,
            sendPhase: PendingBubble.scopedSendPhase(for: msg.id, feedbackID: store.sendFeedback?.id, phase: sendPhase),
            animatesTransition: false,
            retry: { model.retry(key, msg) },
            discard: { model.discard(key, msg) }
        )
            .chatMark("chat.outbox.\(msg.state).\(msg.id.uuidString)")
            .flippedBack()
    }

    /// A message kept by the hub after it could not be delivered yet, shown across devices.
    func undeliveredBubble(_ m: UndeliveredMessage) -> some View {
        let target = m.heldForComputer ? model.heldTarget(key, m.id, row: session) : nil
        let offer = HeldRetryOffer(target, m)
        return UndeliveredBubble(
            message: m,
            canManage: !m.heldForComputer || target != nil,
            retryDisabled: model.heldRetryDisabled(offer),
            stoppingBackground: m.isBackgroundBlocked && model.isStoppingBackgroundUndelivered(key),
            animatesTransition: false,
            retry: { Task { await model.retryUndelivered(key, m.id, shown: offer) } },
            discard: { Task { await model.deleteUndelivered(key, m.id, target: target) } },
            stopBackgroundAndSend: m.isBackgroundBlocked ? { Task { await model.stopBackgroundTasksAndSend(key, m.id) } } : nil
        )
            .chatMark("chat.undelivered.\(m.state).\(m.id)")
            .flippedBack()
    }

    @inline(never) func resolveScrollLines() -> [ChatLine] {
        VisibleScenePolicy.permits(scenePhase) && scratch.presentationActive ? currentLines() : scratch.lines
    }

    @inline(never) func chatScroll() -> AnyView {
        let lines = resolveScrollLines()
        return buildChatScroll(lines: lines)
    }

    @inline(never) func buildChatScroll(lines: [ChatLine]) -> AnyView {
        let store = store
        let pending = shownPending
        let floatingCollapsed = compactFloatingCollapsed
        let under: CGFloat = {
            #if os(iOS)
            floatingCollapsed ? 0 : underFooter
            #else
            underFooter
            #endif
        }()
        let bottomContentMargin: CGFloat = {
            #if os(iOS)
            floatingCollapsed
                ? CompactFloatingChromeMetrics.bottomScrollClearance(safeBottom: paneSafeBottom)
                : underFooter
            #else
            underFooter
            #endif
        }()
        #if os(iOS)
        let questionLayout = scratch.questionReadLayout(for: shownKey, build: listBuild)
        let drawnThreshold = Double.ulpOfOne
        #else
        let questionLayout: ChatQuestionReadLayout? = nil
        let drawnThreshold = 0.01
        #endif
        // Two statements: as one expression Swift 6.2 could not type-check it in time.
        let list = ScrollView {
            chatRows(store: store, lines: lines, pending: pending, questionLayout: questionLayout)
                .frame(maxWidth: readingMeasure, alignment: .leading)
                .frame(maxWidth: .infinity)
                // A long code block's title bar stays under the header while the block scrolls (#25186).
                .environment(\.codeBarTop, codeBarTop)
                .environment(chrome)
        }
        .id(listBuild) // built again after a fold that left it drawing nothing (`listBuild`)
        // Side margins as scroll content margins, not padding: jumping to a row aligns its leading edge with the
        // margin instead of the screen edge (padding shifted the page 16pt sideways after landing on a row).
        .contentMargins(.horizontal, layout.reading ? Theme.PhoneChats.inset : Theme.Space.m, for: .scrollContent)
        .onScrollTargetVisibilityChange(idType: String.self) { ids in
            guard scratch.presentationActive else { return }
            scratch.visibleLines = ids
            // Avoid inserting/removing PlanPill in the footer mid-drag, which shifts the inverted ScrollView under
            // the user's finger; `handleScrollPhaseChange` syncs once scrolling returns to `.idle`.
            if !scratch.userDragging { syncPlanLineShown() }
        }
        // Any part of a row on screen: `visibleLines` counts a row once half of it is, and a line taller than two
        // screens never is. None at all after a landing is a blank page (`mendBlankLanding`).
        .onScrollTargetVisibilityChange(idType: String.self, threshold: drawnThreshold) { ids in
            guard scratch.presentationActive else { return }
            scratch.drawnLines = ids
            if !ids.isEmpty { SDKOperations.chatDrawn(shownKey, lines: lines.count, streaming: liveShown) } // #40918
            // The oldest dozen lines start loading the page before them: by the time you reach the top it is usually
            // there (pages with screenshots run to megabytes and take seconds). Here, not an `onAppear` on every row:
            // each row the lazy list made while scrolling then ran an action and an update of the page for nothing.
            let oldestWindow = lines.prefix(12)
            if oldestWindow.contains(where: { ids.contains($0.id) }) {
                prefetchOlder()
            } else if !oldestWindow.isEmpty {
                scratch.olderPaging.oldestEdgeCleared()
            }
            mendMissingRowSoon()
            #if os(iOS)
            scratch.observeQuestionReads(questionLayout)
            #endif
        }
        .flippedBack() // the scroll view itself upside down; every row above is flipped back
        .coordinateSpace(.named(CodeBarTop.list)) // the list's frame, margins and all: where a pinned code bar's line starts
        // Safe areas would land on the wrong ends of a flipped scroll view: ignore them and add the room ourselves.
        // (Content top = the composer side on screen, content bottom = the navigation side.) The newest end has the
        // room that says the conversation ends there (`endRoom`); it scrolls with the rows, so a little way up they still
        // go right down to the footer.
        // The header floats over the list (Agents): the oldest end leaves its full height free, so nothing hides
        // under it; the list's own frame never changes as it folds, so folding never moves the messages.
        // Where the list runs on behind the footer (`underFooter`) its newest end has that much more room: every message
        // rests where it would on a list ending at the footer, and the offset past the inset (`newestGap`) is the same.
        .contentMargins(.top, Self.endRoom + bottomContentMargin, for: .scrollContent)
        .contentMargins(.bottom, headerRoom + Theme.Space.xs, for: .scrollContent)
        .scrollIndicators(.hidden)
        // iOS 26's soft edge blur works out its region on the unflipped view and fogged the whole list.
        .scrollEdgeEffectHiddenWhenSupported(true, for: .all)
        .scrollPosition($position)
        .transaction { transaction in
            if !scratch.presentationActive { transaction.disablesAnimations = true }
            // The flipped list already has an exact edge to follow. Keeping a replaced row by its estimated
            // height lets SwiftUI offset that edge when a live reply becomes several measured transcript rows.
            // A short user glance near the newest end has no `.top` edge, but needs the same protection while
            // work rows and their background-built replacements update.
            if ChatListRebuildRestore.disablesContentOffsetAdjustment(
                follows: follow.follows,
                nearNewest: follow.near,
                edgeIsNewest: position.edge == .top,
                userPositioned: position.isPositionedByUser,
                holding: pin.holding,
                jumping: jumpRun.running
            ) {
                transaction.scrollContentOffsetAdjustmentBehavior = .disabled
            }
        }
        // The part over the footer: what the page shows of the list, as the follow, the landings and the navigator take it.
        // Measured in `MessageMenu.area` (local to this chat page) and quantized to whole points so horizontal shell/drawer
        // slides never fire `onGeometryChange` (#48751).
        .onGeometryChange(for: ListFrame.self, of: { g in
            #if DEBUG || PERF_SIGNPOST
            ChatBaseline.count("transcriptMeasurement")
            #endif
            let raw = g.frame(in: .named(MessageMenu.area))
            let minY = raw.minY.rounded()
            let edge = raw.maxY.rounded()
            let shownHeight = max(0, (edge - minY) - under).rounded()
            let f = CGRect(x: raw.minX.rounded(), y: minY, width: raw.width.rounded(), height: shownHeight)
            return ListFrame(shown: f, edge: edge)
        }) { frame in
            let rect = frame.shown
            let old = scratch.listFrame, oldEdge = scratch.listEdge
            // SwiftUI may deliver this frame before the scene becomes active and keep it on activation.
            scratch.listFrame = rect
            scratch.listEdge = frame.edge
            pin.listFrame = CGRect(x: rect.minX, y: rect.minY, width: rect.width, height: max(0, frame.edge - rect.minY))
            guard scratch.presentationActive else { return }
            pin.riseTop = riseTop
            // Drawn upside down from its bottom edge, the list moves everything on it when that edge moves: what sits
            // under it came or went (the queue strip taken as the next turn started moved the rows the user had open
            // 60 pt down, #3005). The pin puts a held row back. Only that edge: its top edge moving moves nothing on
            // it, and going by the list's height the pin moved a work line's header 40 pt by itself (`UnfoldTests`).
            // The list's own edge, not the foot of the part over the footer: under a floating composer the footer's
            // height changing moves that foot and not the list (#28118). The list's edge went 40 pt down and back in
            // two passes as the footer changed, the room under the footer changed with the second, and only the first
            // reached the pin: the tapped row moved 40 pt, and a work line opened at the newest end rose past the bar.
            // Not for the keyboard: the newest stays above it, as it always has.
            if old.height > 0, !KeyboardState.shared.isUp { pin.resized(by: frame.edge - oldEdge) }
            #if os(iOS)
            scratch.observeQuestionReads(questionLayout)
            #endif
        }
        .scrollDismissesKeyboard(.interactively)
        .contentShape(.rect)
        .simultaneousGesture(TapGesture().onEnded { menu.dismiss(); Keyboard.dismiss() })
        // Only the user's own scrolling closes the bar; content streaming in also moves the offset (.animating).
        .onScrollGeometryChange(for: ListScroll.self, of: {
            ListScroll(offset: $0.contentOffset.y, height: $0.containerSize.height - under, x: $0.contentOffset.x,
                       top: $0.contentInsets.top, content: $0.contentSize.height,
                       shown: $0.containerSize.height + $0.contentInsets.top + $0.contentInsets.bottom - under,
                       farthest: $0.contentSize.height - $0.containerSize.height - $0.contentInsets.top)
        }) { old, new in
            guard scratch.presentationActive else { return }
            #if os(iOS)
            scratch.observeQuestionReads(questionLayout)
            #endif
            scratch.offsetX = new.x
            #if DEBUG
            scratch.scrollY = new.offset
            scratch.contentHeight = new.content
            #endif
            // A work line folded with hundreds of points of it open, and what is left fits on one screen: the scroll view
            // put its offset back inside the shorter content (from far up to the newest end) and the upside-down lazy
            // list drew nothing there, ever: the content area blank, nothing to drag, no new line arriving in a held-back
            // chat to lay it out again, until the app was killed (#686). It is built again; all of it fits, so nothing
            // of where it was is lost. Nothing above to read any more either: it follows again.
            // Fits on one screen by what the page shows of the list (`shown`): `height` leaves out the content insets
            // (80 pt at each end in Persona's chat, 2026-12-09), and a work line folded to about 600 pt there, shorter
            // than the screen and longer than `height`, was left blank now and then (ScrollToBottomTests' testC).
            // The content goes in two steps, up to a second apart (3400, 1300, 600 pt): after the first, the list already
            // rested past the end of what was left, blank and with ↓ up for that second. Left past its end after folding
            // a line it held anchored (opened at the newest end, and going back there now), it is built again then too.
            // Not after a fold where the user reads: at the oldest end the list rests past it for a moment too, and the
            // scroll view puts it back, the tapped row under the finger (`KeepTappedRowTests`); built again, it went to
            // the newest end.
            if new.content < old.content, Date.now.timeIntervalSince(scratch.foldedAt) < 1.5, !scratch.userDragging,
               new.content <= new.shown && old.content > old.shown
                || scratch.foldedAnchored && new.offset > new.farthest + 0.5 {
                listBuild += 1
                setFollow { $0.follow() }
                // Built again, the list goes to its newest end, and SwiftUI did not always report that last move: the
                // page kept the offset from before (49 pt short) and took the chat for one not at its newest. Read from
                // the list.
                let generation = jumpRun.generation
                Task { @MainActor in
                    for _ in 0..<12 where (pin.measuredNewestGap ?? .infinity) > 0.5 {
                        try? await Task.sleep(for: .milliseconds(50))
                    }
                    if generation == jumpRun.generation { reconcileNewestGeometry() }
                }
            }
            scratch.atNewest = new.offset <= -new.top + 0.5
            scratch.newestGap = new.offset + new.top
            setFollow { $0.scrolled(gap: scratch.newestGap) }
            handleAssistantDockScroll(heightChanged: abs(old.height - new.height) >= 0.5, userDragging: scratch.userDragging)
            chrome.offset = new.offset
            // A height change (keyboard) moves the offset too: that is not the user scrolling.
            if old.height != new.height { return }
            scrolled(by: new.offset - old.offset)
        }
        .onScrollPhaseChange { old, phase in
            if scratch.presentationActive || phase == .idle { handleScrollPhaseChange(from: old, to: phase) }
        }
        // In parts: as one expression Xcode 26.0 could not type-check it in time (#2571), and Xcode 26.3 not even in two (#2963).
        let base = list
        .environment(menu)
        .environment(\.chatPin, pin)
        #if os(iOS)
        .environment(\.messagePlacementHub, model.link(shownKey.group))
        .background {
            FullPageEnvironmentReader(page: fullPage)
            FullPageAnchor { [fullPage] in fullPage.setAnchor($0) }
        }
        #endif
        let hooked = base
        #if DEBUG
        .onAppear {
            if let fixture = streamScrollFixture { startHandoffTrace(fixture) }
        }
        .onDisappear { streamScrollFixture?.handoff.stop() }
        #endif
        // The sheets and the rest of the chain start from an erased list (#9709, `MainPagesStackTests`): as one type,
        // the list's chain with its scroll view and rows was about a hundred levels deep, and the chat pane's first
        // render built its runtime metadata on top of the page's getters, 515 KB deep in a Debug build.
        let presented = applyChatMessageMoreDialog(applyChatMessageSheets(hooked.stackSegment()))
        // Stage the onChange/task modifier tail as its own expression. Written as a dot-continuation of
        // `return presented` it was one ~18-level generic chain that Xcode 26.0 could not type-check in
        // reasonable time (ChatView.swift:3757 error, #21353; the same split as #2971). Runtime unchanged.
        let tailed = presented
        // New content while following: back to offset 0 (exact; nothing to estimate).
        .onChange(of: store.clearGeneration) { _, _ in
            invalidateScrollWork()
            if case .line = entry { entry = nil }
            userInputIndex = nil
            navigationJump = nil
            scrub = EdgeScrubState()
            scratch.olderPaging.reset()
            frozen = nil
            userScrolled = false
            quoteFlash = nil
            scratch.scrollGesture.reset()
            scratch.visibleLines.removeAll()
            visiblePlanCallID = nil
            #if os(iOS)
            directionLink = nil
            directionLinkRequest = nil
            earlierHistoryRequest = 0
            earlierFeedFailed = false
            #endif
            pin.release()
            setFollow { $0.follow() }
            position = ScrollPosition(idType: String.self)
            settleAtEnd()
        }
        .onChange(of: store.history) { old, _ in
            if old != nil { invalidateScrollWork() }
        }
        .onChange(of: store.showingEarlierHistory) { _, _ in
            invalidateScrollWork()
            userInputIndex = nil
            navigationJump = nil
            scrub = EdgeScrubState()
        }
        .onChange(of: store.resets) { _, _ in
            frozen = nil // the snapshot's items are gone
            editBranches.noteTranscriptChanged(history: store.history, tailID: store.items.last?.id)
        }
        .onChange(of: follow.holdsBack) { _, holds in
            ChatTrace.shared.note(shownKey, "\(holds ? "hold back" : "let go") mode=\(follow.mode) near=\(follow.near ? 1 : 0) touching=\(follow.touching ? 1 : 0)")
            if !holds {
                frozen = nil
            } else if let last = store.items.last {
                let current = currentLines()
                let failed = ChatLines.placeFailed(current, store.pending, writtenAt: store.writtenAt).before
                let undeliveredFailed = ChatLines.placeUndelivered(current, keptUndelivered, writtenAt: store.writtenAt).before
                frozen = Frozen(seq: last.seq, part: last.part, live: liveTurnID,
                                text: drawsLive && liveShown ? store.liveText : "",
                                minimalReplyProgress: showsMinimalReplyProgress,
                                pending: Set(store.pending.map(ChatLines.frozenKey)), failedAt: ChatLines.failedLines(failed),
                                undeliveredAt: ChatLines.failedUndeliveredLines(undeliveredFailed))
            }
        }
        // Split the long dot-continuation tail into staged expressions (#21353, same split as #2971): a single
        // `let tailed = presented` still leaves every following modifier in one initializer expression, and the
        // multi-statement onChange/task closures are re-checked with the whole chain during solver backtracking
        // (measured ~13.7s -> ~1.4s for chatScroll's body under Swift 6.4.3). Runtime and modifier order unchanged.
        let tailedB = tailed
        .onChange(of: store.rows.last?.id) { _, _ in contentArrived(foldChrome: false) }
        .onChange(of: lines.count, initial: true) { _, _ in landEntry(lines) }
        .onChange(of: store.backlogBuilt) { _, _ in landEntry(lines) }
        .onChange(of: liveTurnID) { _, _ in contentArrived(foldChrome: false) }
        .task(id: awaitDeadline) {
            guard let end = awaitDeadline, end > .now else { return }
            try? await Task.sleep(for: .seconds(end.timeIntervalSinceNow + 0.1))
            if !Task.isCancelled { awaitTick &+= 1 }
        }
        // Following the newest as it streams in folds the chrome too (once the user has taken the list).
        // Not while a tapped header is held in place (`ChatPin`): opening a work line loads its steps.
        .onChange(of: store.items.count) { _, _ in
            contentArrived(foldChrome: true)
            if !scratch.userDragging { syncPlanLineShown() }
            editBranches.noteTranscriptChanged(history: store.history, tailID: store.items.last?.id)
            Task { await editBranches.syncBranchOverlayIfNeeded(key: shownKey, store: store, model: model) }
        }
        let tailedC = tailedB
        .modifier(ChatStreamFollow(store: store, enabled: !minimalReplies) { contentArrived(foldChrome: true) })
        .background { model.voice?.tailFollower(key: key) { contentArrived(foldChrome: false) } } // a voice call's captions, likewise
        // Your own message brings you to the newest — only yours (one typed on the computer, or sent by another session,
        // used to pull you out of the history you were reading too), and only if you have not scrolled since sending it:
        // Claude can take it in seconds later, while you went back up to read (2026-10-30).
        .onChange(of: lastPromptID) { old, new in
            guard old != nil, let new, let item = store.items.last(where: { $0.id == new }), let text = item.text,
                  let i = scratch.sentHere.firstIndex(where: { PendingMessage.tied(item, to: $0.id) ?? PendingMessage.same(text, $0.text) })
            else { return }
            scratch.sentHere.remove(at: i)
            guard scratch.lastUserScroll < scratch.sentAt else { return }
            invalidateScrollWork()
            setFollow { $0.follow() }
            scrollToEnd()
        }
        .onChange(of: store.pending.count) { old, new in
            guard new > old else { return }
            scratch.sentHere = Array((scratch.sentHere + store.pending.map { (id: $0.id, text: $0.text) }).suffix(20))
            scratch.sentAt = .now
            invalidateScrollWork()
            setFollow { $0.follow() }
            scrollToEnd(animated: true)
        }
        // Parse what rows will show (Markdown, paths) in the background as messages load: scrolling then only lays out.
        .tabActiveTask(id: prewarmKey) { await prewarmRows() }
        return tailedC.stackSegment()
    }

    #if DEBUG
    /// Posted (Darwin notification) when a flick of the user's starts to glide, with `-probes YES`.
    static let glideNote = "dev.persona.test.chat-glide"

    func startHandoffTrace(_ fixture: StreamScrollFixture.Model) {
        fixture.handoff.start { [weak fixture] now in
            guard let fixture else { return false }
            let trace = fixture.handoff
            trace.list = pin.list
            guard fixture.phase == .streaming || fixture.phase == .finishing || fixture.phase == .finished else { return true }
            return traceHandoffFrame(fixture, now: now)
        }
    }

    func traceHandoffFrame(_ fixture: StreamScrollFixture.Model, now: CFTimeInterval) -> Bool {
        let trace = fixture.handoff
        let viewport = scratch.listFrame
        func visible(_ frame: CGRect?) -> Bool {
            guard let frame else { return false }
            return frame.intersection(viewport).height > 1
        }
        var parts = 0
        var finalReplyVisible = false
        var workLive = false
        var hasWork = false
        for line in scratch.lines {
            switch line.content {
            case .answerPart(let item, _, _, let count) where item.id == fixture.replyID:
                parts = count
                finalReplyVisible = finalReplyVisible || visible(trace.frame(line.id))
            case .row(.assistant(let item)) where item.id == fixture.replyID:
                finalReplyVisible = visible(trace.frame(line.id))
            case .work(let id, _, let live, _, _) where id == fixture.workID:
                hasWork = true
                workLive = live
            default: break
            }
        }
        let reading = follow.mode == .reading
        let liveVisible = visible(trace.liveFrame)
        // A reader may have frozen the projection before the turn started. Its saved transcript can finish the
        // work while the reading snapshot continues to render the same rows.
        let finishedWorkBehindAnchor = reading && fixture.scenario == .work
            && store.items.contains { $0.kind == .toolUse } && liveTurnID == nil
        let anchor = reading ? trace.anchor(in: viewport, locking: fixture.phase != .streaming) : (nil, false)
        let gap = pin.list.map { list in
            let offset = list.layer.presentation()?.bounds.minY ?? list.contentOffset.y
            let inset = list.adjustedContentInset.top
            let measured = list.contentOffset.y + inset
            let drawn = offset + inset
            return abs(drawn) > abs(measured) ? drawn : measured
        }
        let frame = ScrollTrace.HandoffFrame(
            newestGap: gap, following: follow.follows, reading: reading, replyVisible: liveVisible || finalReplyVisible,
            finalReplyVisible: finalReplyVisible, waitingForItem: store.liveDone && store.rows.last?.id != fixture.replyID,
            anchorY: anchor.0, anchorIsLive: anchor.1, startMends: scratch.startMends, splitParts: parts,
            workLive: workLive || (reading && fixture.scenario == .work && liveTurnID != nil),
            workFinished: (hasWork && liveTurnID == nil) || finishedWorkBehindAnchor
        )
        return trace.record(frame, now: now, measuring: fixture.phase != .streaming, finished: fixture.phase == .finished)
    }

    /// One `ScrollTrace` state line. Out of the modifier chain: inline, its interpolation helped the chain time out (#2963).
    static func traceLine(follow: ChatFollow, frozen: Frozen?, scratch: ChatScratch, store: ChatStore,
                                  position: ScrollPosition) -> String {
        let mode = "\(follow.mode)\(follow.anchored ? "+anchored" : "") near \(follow.near ? 1 : 0) touch \(follow.touching ? 1 : 0) drag \(scratch.userDragging ? 1 : 0)"
        let held = "frozen \(frozen == nil ? 0 : 1) ftext \(frozen?.text.count ?? -1)"
        let list = " list \(Int(scratch.listFrame.minY))-\(Int(scratch.listFrame.maxY)) ph \(scratch.phase)"
        return "\(mode) \(held) live \(store.liveText.count) items \(store.items.count) gap \(Int(scratch.newestGap)) jumps \(scratch.endJumps)"
            + list + " pos \(traced(position)) slips \(scratch.jumpSlips)"
    }

    /// What SwiftUI's stored position holds, for the trace: an edge, a point, a row's id, or nothing; `user` when the
    /// user's own scrolling put it there (#4788).
    static func traced(_ p: ScrollPosition) -> String {
        let at = if let e = p.edge { "edge:\(e)" } else if let pt = p.point { "pt:\(Int(pt.y))" }
            else if let id = p.viewID(type: String.self) { "id:\(id.suffix(12))" } else { "none" }
        return at + (p.isPositionedByUser ? "/user" : "")
    }
    #endif


    /// The flipped list's offset grows toward older messages. Like Safari's toolbar, the chrome follows the finger:
    /// reading on (toward the newest) folds it as far as the finger goes, going back into the history unfolds it.
    /// Idle time before the open chrome folds itself.
    #if DEBUG
    /// `-openSendMessage` went out this launch.
    static var debugSent = false
    #endif

    static var chromeIdleSeconds: TimeInterval {
        #if DEBUG
        // `-holdChromeOpen YES`: the header never folds by itself (UI tests that tap in it).
        if UserDefaults.standard.bool(forKey: "holdChromeOpen") { return .infinity }
        #endif
        return 3
    }

    /// Something is up over the page (a sheet from the header — the space's tabs —, its ⋯ menu): the header waits. Folded,
    /// it leaves the view tree (`ChromeHeader`), and what it presented would go with it.
    static var somethingPresented: Bool {
        UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.flatMap(\.windows)
            .contains { $0.isKeyWindow && $0.rootViewController?.presentedViewController != nil }
    }

    static func scrollPhase(_ phase: ScrollPhase) -> ChatScrollGesture.Phase {
        if phase == .tracking { return .tracking }
        if phase == .interacting { return .interacting }
        if phase == .decelerating { return .decelerating }
        if phase == .animating { return .animating }
        return .idle
    }

    @inline(never) func handleScrollPhaseChange(from old: ScrollPhase, to phase: ScrollPhase) {
        // The user's own scrolling: a drag, and the glide after a flick. Deceleration alone is not proof — landing
        // on the entry line produced it with no finger down and folded the chrome on open.
        if phase != .idle { scratch.lastActivity = .now }
        SDKOperations.chatScroll(dragging: phase == .interacting, idle: phase == .idle, lines: scratch.lines.count,
                                 streaming: liveShown) // the person's drag, to its end (#40918)
        #if DEBUG
        scratch.phase = "\(old)>\(phase)"
        #endif
        let step = scratch.scrollGesture.transition(from: Self.scrollPhase(old), to: Self.scrollPhase(phase))
        #if DEBUG
        // The user's flick glides on: UI tests that tap during the glide wait for this (`TouchScript`, #3027).
        if step.flick, old != .decelerating, ScreenProbe.enabled { notify_post(Self.glideNote) }
        #endif
        if phase == .idle {
            if step.outcome != .none {
                // Where the user's scrolling stopped decides (nothing if it was the app's). A stationary tap
                // (`.idle -> .tracking -> .idle`, the list never scrolled or glided) is no scrolling: deciding there
                // ended the hold on a row just opened (#3005). Catching a decelerating glide with a tap
                // (`.decelerating -> .tracking -> .idle`) did scroll and settles via `released()`.
                setFollow {
                    switch step.outcome {
                    case .tapped: $0.tapped()
                    case .released: $0.released()
                    case .none: break
                    }
                }
                if scratch.presentationActive {
                    settleChrome()
                    handleAssistantDockScroll(heightChanged: false, userDragging: false)
                    mendMisplacedStartSoon()
                    mendMissingRowSoon()
                }
            }
            if scratch.presentationActive { syncPlanLineShown() }
            #if os(iOS)
            floatingChrome.state.endDrag()
            #endif
        }
        // On this upside-down list (`flippedBack`) `.scrollDismissesKeyboard(.interactively)` never put the keyboard
        // away while scrolling (#1823). A real drag does it; a touch that may still be a tap (.tracking) does not, so
        // a field inside the list ("Other answer…") keeps the keyboard it opens.
        if phase == .interacting || (phase == .tracking && old == .decelerating) {
            invalidateScrollWork()
        }
        if phase == .interacting {
            #if os(iOS)
            if old != .interacting { floatingChrome.state.beginDrag() }
            #endif
            Keyboard.dismiss()
            // Clear any stale row ID left in SwiftUI's ScrollPosition (from a prior landing, quote jump, or earlier
            // drag) once the user begins dragging so subsequent content/layout changes cannot pull the list back to
            // that old row. Preserves edge-mode positions, active pin holds, and in-flight programmatic jumps.
            if !pin.holding, landing == nil, !jumpRun.running,
               position.viewID(type: String.self) != nil {
                position = ScrollPosition(idType: String.self)
            }
        }
        if phase == .tracking || phase == .interacting {
            scratch.lastUserScroll = .now
            menu.dismiss()
            entry = nil // the user scrolls on their own: no landing on the saved place after this
            userScrolled = true
            setFollow { $0.touched() } // nothing changes until the finger lets go
        }
        if phase == .interacting || step.flick {
            scratch.olderPaging.userDragged()
            if scratch.olderPaging.shouldPrefetchOnDrag(
                hasMore: store.hasMore,
                loading: store.isLoadingOlder,
                oldestLines: scratch.lines.prefix(12).map(\.id),
                drawnLines: scratch.drawnLines
            ) {
                prefetchOlder()
            }
        }
    }

    func syncPlanLineShown() {
        let visible = latestPlan.flatMap { plan in
            scratch.planRowIDs[plan.callID].flatMap { scratch.visibleLines.contains($0) ? plan.callID : nil }
        }
        if visiblePlanCallID != visible { visiblePlanCallID = visible }
    }

    @inline(never) func handleAssistantDockScroll(heightChanged: Bool, userDragging: Bool) {
        guard style == .assistant, !(model.voice?.isLive(on: key) ?? false) else { return }
        if let action = dock.evaluateScroll(gap: scratch.newestGap, userDragging: userDragging, heightChanged: heightChanged) {
            withAnimation(Theme.Motion.state) { dock.apply(action) }
        }
    }

    func scrolled(by delta: CGFloat) {
        #if os(iOS)
        handleCompactFloatingDrag(delta: delta)
        #endif
        guard style == .dev, pane == .chat, scratch.userDragging, delta != 0 else { return }
        scratch.lastActivity = .now
        let folded = min(max(chrome.collapse - delta, 0), chrome.maxCollapse)
        guard folded != chrome.collapse else { return }
        chrome.fold(to: folded)
        if folded > 0, overviewUI.showOverview { overviewUI.showOverview = false } // the sheet goes with the chrome
    }

    /// The "…" menu, in the custom header (Agents) or the system bar (assistant).
    /// Opens the review of this session's changes, when the hub reviews (`git_review`) and the session has a folder; nil
    /// on the Mac (frozen) and elsewhere. `nil` scope: the one the session last used.
    var openReview: ((GitReviewScope?) -> Void)? {
        #if os(iOS)
        guard style == .dev, model.features(key.group).contains("git_review"), let cwd = session?.cwd, !cwd.isEmpty else { return nil }
        return { scope in
            actions.pendingReviewFallback = nil
            reviewRequest = ReviewRequest(scope: scope)
        }
        #else
        return nil
        #endif
    }

    #if os(iOS)
    func reviewPage(_ r: ReviewRequest) -> some View {
        let sessionKey = key
        let cwd = session?.cwd ?? ""
        return ReviewPage(key: sessionKey, cwd: cwd, scope: r.scope, targetFile: r.targetFile,
                          onFallbackFile: { path in
                              actions.pendingReviewFallback = (
                                  sessionKey: sessionKey,
                                  ref: FileRef(group: sessionKey.group, machineID: sessionKey.machineID, path: path, cwd: cwd)
                              )
                          },
                          api: { [model, sessionKey] in model.api(sessionKey.group) })
            .environment(model)
            .presentationSizing(.page) // the iPad's too: room for the diffs, not the small form
    }

    func handleReviewDismiss() {
        guard let pending = actions.pendingReviewFallback else { return }
        actions.pendingReviewFallback = nil
        guard pending.sessionKey == key else { return }
        file = pending.ref
    }
    #endif

    /// ⋯ and its menu, in the open header and in the folded slim bar (#7962): one menu, so an item added to
    /// `moreMenuItems` shows in both. `label` is how each draws the button (the open one in glass, the slim bar's bare).
    func moreMenu<Look: View>(@ViewBuilder label: () -> Look) -> some View {
        #if os(iOS)
        Menu(content: { moreMenuItems }, label: label)
            .labelOnlyMenu()
            .accessibilityLabel("More")
            .accessibilityIdentifier("chat.more")
        #else
        Menu(content: { moreMenuItems }, label: label)
            .labelOnlyMenu()
            .accessibilityLabel("More")
            .accessibilityIdentifier("chat.more")
        #endif
    }

    @ViewBuilder var moreMenuItems: some View {
        // Manual mark as read (#7356): opening the chat left it Unread; this is how it stops being
        if model.manualRead(in: key.group), session?.unlisted != true, session?.state == .unread {
            Button { model.markSeen(key) } label: { Label("Mark as Read", systemImage: Theme.Icon.success).lineLimit(1) }
                .accessibilityIdentifier("chat-mark-read")
        }
        if isBotmuxSession { BotmuxModePicker(mode: $botmuxMode) }
        #if os(iOS)
        if horizontalSizeClass == .regular {
            if headerShellPlacements.effectiveHeaderVisibility(.find) != .hidden {
                Button { duoExtras.showInChatSearch = true } label: {
                    Label(String(localized: "Find in Chat"), systemImage: Theme.Icon.search)
                }
                .accessibilityIdentifier("chat-find-action")
            }
            if ContextUsage(session) != nil,
               headerShellPlacements.effectiveHeaderVisibility(.contextDetails) != .hidden {
                Button { duoExtras.showContextInspector = true } label: {
                    Label(String(localized: "Context Details [Context Inspector]"), systemImage: Theme.Icon.context)
                }
                .accessibilityIdentifier("chat-context-inspector-action")
            }
            if Self.showsWideWidthToggle(isRegular: horizontalSizeClass == .regular, isPhone: UIDevice.current.userInterfaceIdiom == .phone) {
                Button {
                    withAnimation(Theme.Motion.standard) { wideWidth.toggle() }
                } label: {
                    Label(wideWidth ? String(localized: "Standard Width") : String(localized: "Wide Width"),
                          systemImage: Theme.Icon.expand)
                }
                .accessibilityIdentifier("chat-width-toggle")
            }
        }
        if style == .dev, let host { hostedMenuItems(host) }
        if style == .dev, let session {
            if headerVisibility(.overview) == .more, model.connection.shown == .online {
                Button { overviewUI.openOverview() } label: {
                    Label("Session overview [Session Overview]", systemImage: Theme.Icon.info)
                }
                .accessibilityIdentifier("chat-overview-action")
            }
            // Not the header's to observe: the facts read the machines, links and pins (#10231).
            AgentActionMenuReader(session: session, currentPane: pane, hosted: host != nil, showsSpace: openSpace != nil,
                                  showsLinkedTodo: host?.showsLinkedTodo ?? true,
                                  sides: sides, usesHeaderPlacements: true, handlers: agentMenuHandlers).stackSegment()
            if !session.assistant, !session.unlisted, model.features(session.group).contains(CrossModelReviewWire.sessionReviewFeature) {
                SessionReviewMenu(session: session, interactions: model.interactions(for: key), reviewModel: sessionReview).stackSegment()
            }
        } else if session?.canAttach == true {
            Button { Task { await model.attach(key) } } label: { Label("Attach Live", systemImage: Theme.Icon.link).lineLimit(1) }
        }
        if style == .assistant {
            if status.isActive, session?.canInterrupt == true {
                Button { Task { await model.interrupt(key) } } label: { Label("Interrupt [Composer Buttons f9d193]", systemImage: Theme.Icon.interrupt) }
            }
            ModuleViews(place: .chatMenu, context: .init(recent: computerActivity?.machine, from: key))
            if let s = session {
                Button { UIPasteboard.general.string = s.cwd } label: { Label("Copy Directory", systemImage: Theme.Icon.folder) }
                if s.status.isLive && s.canClose {
                    Button(role: .destructive) { closing = s } label: { Label("Stop and Close Agent…", systemImage: Theme.Icon.end).lineLimit(1) }
                }
                if s.canDelete {
                    Button(role: .destructive) { deleting = s } label: { Label("Delete Chat…", systemImage: Theme.Icon.delete).lineLimit(1) }
                }
                if model.canDeleteAssistantConversation(s) {
                    Button(role: .destructive) {
                        deletingAssistant.requestConfirmation(for: s, canDelete: true)
                    } label: {
                        Label(ConversationDeleteText.menuTitle, systemImage: Theme.Icon.delete).lineLimit(1)
                    }
                    .accessibilityIdentifier("chat-assistant-delete-conversation")
                }
            }
        }
        #else
        legacyMoreMenuItems
        #endif
    }

    #if !os(iOS)
    @ViewBuilder var legacyMoreMenuItems: some View {
            if style == .dev, let host { hostedMenuItems(host) }
            if let s = session, let todo = s.todo,
                TodosLogic.isOnTodosHub(sessionGroup: s.key.group, hubGroup: model.hub?.group) {
                Button {
                    showTodoDetail = true
                } label: {
                    Label(todo.title, systemImage: Theme.Icon.todo)
                }
            }
            if style == .dev {
                if session?.canTerminal == true {
                    Button { openTerminal() } label: { Label("Terminal", systemImage: Theme.Icon.terminal).lineLimit(1) }
                }
                #if os(iOS)
                // Its computer is read only for a session that isn't running: a live chat never watches the machines (P5).
                if let s = session, s.status == .offline || s.status == .unknown { resumeMenuItem(s) }
                #endif
                if pane != .chat {
                    Button { withAnimation(Theme.Motion.standard) { pane = .chat } } label: { Label("Back to Chat", systemImage: SessionPane.chat.symbol) }
                }
                ForEach(panes.filter { $0 == .files || $0 == .git }) { p in
                    Button { withAnimation(Theme.Motion.standard) { pane = p } } label: {
                        Label(paneBadges[p].map { String(localized: "\(p.title) (\($0))") } ?? p.title, systemImage: p.symbol)
                    }
                }
                #if os(iOS)
                if let open = openReview {
                    Button { open(nil) } label: { Label("Review Changes", systemImage: Theme.Icon.reviewChanges).lineLimit(1) }
                }
                #endif
                if let session, !session.assistant, !session.unlisted, model.features(session.group).contains(CrossModelReviewWire.sessionReviewFeature) {
                    SessionReviewMenu(session: session, interactions: model.interactions(for: key), reviewModel: sessionReview)
                }
                if canPreview {
                    Button { previewing = true } label: { Label("Preview", systemImage: Theme.Icon.servedPage).lineLimit(1) }
                        .accessibilityIdentifier("chat-preview")
                }
                if !model.isDemo, let s = session, !s.assistant, !s.unlisted {
                    Button { sharingAgentSession = true } label: { Label("Share", systemImage: Theme.Icon.share).lineLimit(1) }
                        .accessibilityIdentifier("agent-share")
                }
                // The header's status line shows only running subagents: finished, folded and cross-machine ones live in
                // Session Overview's Subagents section (a hosted sheet still keeps its own strip).
                let subagentTotal = session.map { ChildSessions.totalSubagentCount($0, heldChildren: model.childRows(key)) } ?? 0
                if host == nil, subagentTotal > 0 {
                    Button { overviewUI.openOverview(focus: .subagents) } label: {
                        Label(String(localized: "Subagents (\(subagentTotal)) [Session Overview]"), systemImage: Theme.Icon.subagent).lineLimit(1)
                    }
                }
                // Its side sessions (#7944), as the header's chip opens them.
                let sides = self.sides
                if !sides.isEmpty {
                    Button { sideUI.showList = true } label: {
                        Label(SideSessionsSheet.menuTitle(sides.count), systemImage: Theme.Icon.sideSessions).lineLimit(1)
                    }
                    .accessibilityIdentifier("side-sessions-menu")
                }
            }
            if session?.canAttach == true {
                Button { Task { await model.attach(key) } } label: { Label("Attach Live", systemImage: Theme.Icon.link).lineLimit(1) }
            }
            if status.isActive, session?.canInterrupt == true {
                Button { Task { await model.interrupt(key) } } label: { Label("Interrupt [Composer Buttons f9d193]", systemImage: Theme.Icon.interrupt) }
            }
            // By `capabilities.rename` where the node says (a runtime's session, #6294), else a terminal's.
            if style == .dev, let s = session, s.canRename {
                Button { renaming = s } label: { Label("Rename… [Assistant Sidebar ec4cd0]", systemImage: Theme.Icon.edit) }
            }
            if style == .dev, session?.unlisted != true {
                Button { model.toggleMute(key) } label: {
                    Label(model.isMuted(key) ? String(localized: "Unmute [Chat View 3834f9]") : String(localized: "Mute"), systemImage: model.isMuted(key) ? Theme.Icon.unmute : Theme.Icon.mute)
                }
            }
            ModuleViews(place: .chatMenu, context: .init(machine: session?.assistant == true ? nil : key.machineRef,
                                                         recent: computerActivity?.machine, from: key))
            Divider()
            if let s = session {
                if s.canTerminal {
                    Button { UIPasteboard.general.string = "\(s.resumeCommand) \(s.sourceThreadID ?? s.sessionID)" } label: {
                        Label("Copy Resume Command", systemImage: Theme.Icon.copy).lineLimit(1)
                    }
                }
                Button { UIPasteboard.general.string = s.cwd } label: { Label("Copy Directory", systemImage: Theme.Icon.folder) }
                if host == nil, let space = s.spaceKey, let openSpace {
                    Button { openSpace(space) } label: { Label("All Agents in Space", systemImage: Theme.Icon.space) }
                }
                if s.status.isLive && s.canClose { // `capabilities.close` where the node says (#6294), else a terminal's
                    Button(role: .destructive) { closing = s } label: {
                        Label("Stop and Close Agent…", systemImage: Theme.Icon.end).lineLimit(1)
                    }
                }
                if s.canDelete {
                    Button(role: .destructive) { deleting = s } label: {
                        Label("Delete Chat…", systemImage: Theme.Icon.delete).lineLimit(1)
                    }
                }
                if s.assistant, model.canDeleteAssistantConversation(s) {
                    Button(role: .destructive) {
                        deletingAssistant.requestConfirmation(for: s, canDelete: true)
                    } label: {
                        Label(ConversationDeleteText.menuTitle, systemImage: Theme.Icon.delete).lineLimit(1)
                    }
                    .accessibilityIdentifier("chat-assistant-delete-conversation")
                }
            }
    }

    #endif

    #if os(iOS)
    var agentMenuHandlers: AgentMenuHandlers {
        let handlers = AgentMenuHandlers()
        handlers.navigate = { _, destination in
            switch destination {
            case .terminal(let resume):
                if resume { resumeInTerminal() } else { openTerminal() }
            case .pane(let target):
                withAnimation(Theme.Motion.standard) { pane = target }
            case .review:
                openReview?(nil)
            case .preview:
                previewing = true
            case .subagents:
                overviewUI.openOverview(focus: .subagents)
            case .sideSessions:
                sideUI.showList = true
            case .space:
                if let space = session?.spaceKey { openSpace?(space) }
            case .share:
                if session?.assistant != true, session?.unlisted != true { sharingAgentSession = true }
            }
        }
        handlers.rename = { renaming = $0 }
        handlers.close = { closing = $0 }
        handlers.delete = { deleting = $0 }
        handlers.linkTodo = { AgentMenuRouting.shared.linkingSession = $0 }
        handlers.openTodo = { _ in showTodoDetail = true }
        handlers.takeover = { session in
            Task {
                if let adopted = await takeoverCoordinator.takeOver(session, model: model) {
                    model.adopt(adopted)
                    switchTo(adopted.key)
                }
            }
        }
        handlers.continueInNewSession = { session in
            Task {
                if let adopted = await takeoverCoordinator.continueInNewSession(session, model: model) {
                    model.adopt(adopted)
                    switchTo(adopted.key)
                }
            }
        }
        return handlers
    }

    func takeAgentMenuDestination() {
        guard let session, let destination = AgentMenuRouting.shared.take(key) else { return }
        agentMenuHandlers.navigate(session, destination)
    }
    #endif

    @inline(never) func applyChatModeConfirmAlert(_ base: AnyView) -> AnyView {
        base
            // Here, not on the header: a pick from the composer's model menu asks too, and the folded header leaves the tree.
            .alert(modeConfirm.map(modeConfirmTitle) ?? "", isPresented: Binding(get: { modeConfirm != nil }, set: { if !$0 { modeConfirm = nil } }),
                   presenting: modeConfirm) { c in
                Button(modeConfirmAction(c), role: .destructive) { applyMode(c.mode) }
                Button("Cancel", role: .cancel) {}
            } message: { c in
                Text(modeConfirmMessage(c))
            }
            .stackSegment()
    }

    @inline(never) func applyChatMessageMoreDialog(_ base: AnyView) -> AnyView {
        base
        .accessibleConfirmationDialog("This Reply", isPresented: Binding(get: { menu.more != nil }, set: { if !$0 { menu.more = nil } })) {
            if let id = menu.more {
                // A new conversation with what was said up to here (#2137). Opened once the dialog is gone: a navigation
                // made while it is still going away is dropped, and the chat stayed on the original.
                Button("Branch to New Chat") {
                    Task {
                        try? await Task.sleep(for: .milliseconds(400))
                        menu.fork?(id)
                    }
                }
            }
        }
        .stackSegment()
    }

    #if os(iOS)
    /// Minimalist top-left floating Liquid Glass capsule for compact single-screen Agent chats:
    /// 1) Back / Sidebar button,
    /// 2) Context progress ring (taps open Context Inspector directly when usage exists, else Session Overview),
    /// 3) Optional soft-tinted Files button when the session has workspace files,
    /// 4) `•••` More menu mounting full `moreMenuItems`.
    @inline(never) func agentCompactFloatingTopBar() -> AnyView {
        let link = model.connection.shown
        let showBack = !hidesBack && !railOpensSidebar
        let hasFiles = panes.contains(.files)
        let capsule = CompactFloatingTopCapsule {
            if showBack {
                Button(action: back) {
                    CompactFloatingTopIconLabel(
                        symbol: backSymbol,
                        font: Theme.Font.secondaryStrong
                    )
                }
                .buttonStyle(.plain)
                .accessibilityLabel(backLabel)
                .modifier(SidebarButtonID(active: backShowsList))
                .overlay(alignment: .topTrailing) {
                    if backShowsList { CompactFloatingWaitingDot() }
                }
            }
            CompactFloatingSessionContextRing(
                key: key,
                connection: link,
                id: "chat-top-context"
            ) {
                if link != .online {
                    showLink = true
                } else if ContextUsage(session) != nil {
                    duoExtras.showContextInspector = true
                } else {
                    overviewUI.openOverview()
                }
            }
            if hasFiles {
                CompactFloatingTintedCircleButton(
                    symbol: Theme.Icon.folder,
                    label: SessionPane.files.title,
                    id: "chat-top-files",
                    tint: Theme.Hue.blue
                ) {
                    withAnimation(Theme.Motion.standard) { pane = .files }
                }
            }
            moreMenu {
                CompactFloatingTopIconLabel(symbol: Theme.Icon.more)
            }
        }
        .padding(.leading, Theme.Space.m)
        .padding(.top, AssistantTopBar.topInset)
        return capsule
            .modifier(SideSessionsPresentation(parent: key, on: host == nil, ui: sideUI))
            .sheet(item: $reviewRequest, onDismiss: handleReviewDismiss) { r in reviewPage(r) }
            .stackSegment()
    }

    #endif

    var compactTitleControl: some View {
        Button { Haptics.tap(); showChrome() } label: {
            HStack(spacing: Theme.Space.sm) {
                // Out of reach: the slim bar says so too (the open header's subtitle explains on a tap).
                if model.connection.shown != .online {
                    ProgressView().controlSize(.mini)
                    Text(ConnectionLabel.text(model.connection.shown, hubRestarting: model.hubUpdate?.restarting == true)).lineLimit(1)
                } else {
                    if let s = session {
                        if !s.assistant { AgentMark(s, side: Theme.Size.markXS) } // its agent before its state (#6390)
                        StatusDot(state: s.state, size: 7, waiting: s.waitsInBackground)
                    }
                    Text(compactTitle).lineLimit(1).truncationMode(.tail)
                }
            }
            .animation(Theme.Motion.standard, value: model.connection.shown)
            .font(Theme.Font.captionStrong)
            .padding(.horizontal, Theme.Space.m)
            .scaledFrame(height: Theme.Size.wellXS)
            .background(Theme.Fill.chip, in: .capsule)
            .contentShape(.capsule)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(model.connection.shown != .online ? String(localized: "\(ConnectionLabel.text(model.connection.shown, hubRestarting: model.hubUpdate?.restarting == true)), show title and tags")
                            : String(localized: "\(compactTitle), show title and tags"))
        .accessibilityIdentifier("chat.compactTitle")
        .titleSaysLink() // the slim bar says Connecting… too: the shell's floating pill does not say it again
    }

    /// The chrome folded away: back, the session's name as the open header says it — tap it for everything again,
    /// where it runs included — and the open header's ⋯.
    var compactChrome: some View {
        HStack(spacing: Theme.Space.flush) {
            Button { back() } label: {
                ThemedIcon(backSymbol).font(Theme.Font.secondaryStrong).dynamicTypeSize(...DynamicTypeSize.xxLarge)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .contentShape(.rect) // hit like the ⋯ (#9699)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(backLabel)
            .modifier(SidebarButtonID(active: backShowsList))
            .noBackWhen(hidesBack)
            Spacer(minLength: 0)
            titleMenu(compactTitleControl)
            Spacer(minLength: 0)
            // The open header's ⋯ and its menu (#7962, the user's call; #3719 had left this spot empty). As wide as ‹,
            // so the capsule stays in the middle and no narrower; the open ⋯'s square to hit. Drawn bare like ‹: the
            // bar is 40 pt, no room for the open header's 44 pt glass. The goal, the loop and background work and the
            // mode are in the open header, a tap away.
            #if os(iOS)
            pinnedAgentShortcut(compact: true)
            #endif
            moreMenu {
                ThemedIcon(Theme.Icon.more).font(Theme.Font.secondaryStrong).dynamicTypeSize(...DynamicTypeSize.xxLarge)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .contentShape(.rect)
            }
        }
        .modifier(StatusBarRowMargins(least: Theme.Space.xs))
        .modifier(SlimBarHeight())
    }

    /// A goal, a loop or background work: a small mark each in a hosted header's one row (#3255).
    var hostedMarks: some View {
            HStack(spacing: Theme.Space.flush) {
                if let goal = session?.goal {
                    Button { Haptics.tap(); showGoal = true } label: {
                        ThemedIcon(Theme.Icon.goal)
                            .font(Theme.Font.labelHeavy)
                            .foregroundStyle(goal.tint)
                            .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellM)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Goal, \(goal.statusLabel): \(goal.headline). Tap to view.")
                    .sheet(isPresented: $showGoal) { GoalSheet(goal: goal) }
                }
                if session?.loop != nil || !(session?.background ?? []).isEmpty {
                    Button { Haptics.tap(); overviewUI.openOverview(focus: .background) } label: { activityMark }
                        .buttonStyle(.plain)
                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellM)
                        .accessibilityLabel("Loop and background tasks, tap to view")
                }
            }
    }

    /// A hosted header's sign of a loop / background tasks: the count by a neutral gear, or the loop arrows. As the open
    /// header's pill (`ActivityChips`), it says how many, not the state: the title's line says that once (#3719).
    var activityMark: some View {
        let bg = session?.background?.count ?? 0
        return HStack(spacing: Theme.Space.xxs) {
            ThemedIcon(bg > 0 ? ActivityChips.backgroundSymbol : ActivityChips.loopSymbol)
                .font(Theme.Font.labelHeavy)
            if bg > 0 { Text("\(bg)").font(Theme.Font.labelHeavy.monospacedDigit()) }
        }
        .foregroundStyle(bg > 0 ? Color.secondary : Theme.loop)
        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellM)
        .contentShape(.rect)
    }


    #if os(iOS)
    /// The title keeps its native position and Share lives in the More menu. One additional pin fits beside them.
    var pinnedAgentAction: ConversationHeaderPlacement? {
        guard style == .dev, let session, let placements = conversationPlacements else { return nil }
        return placements.entries.lazy.filter { $0.visibility == .pinned }
            .compactMap { ConversationHeaderPlacement(rawValue: $0.id.rawValue) }.first { action in
                switch action {
                case .files: self.panes.contains(.files) && self.pane != .files
                case .rename: session.canRename
                case .terminal: session.canTerminal
                case .overview, .newChat, .share, .knowledge, .find, .contextDetails: false
                }
            }
    }

    @inline(never) func pinnedAgentShortcut(compact: Bool) -> AnyView {
        guard let action = pinnedAgentAction else { return AnyView(EmptyView()) }
        let title: LocalizedStringKey
        let symbol: String
        let run: () -> Void
        switch action {
        case .files:
            title = "Files"
            symbol = SessionPane.files.symbol
            run = { withAnimation(Theme.Motion.standard) { pane = .files } }
        case .rename:
            title = "Rename Agent"
            symbol = Theme.Icon.edit
            run = { if let session, session.canRename { renaming = session } }
        case .terminal:
            title = "Terminal"
            symbol = Theme.Icon.terminal
            run = { if session?.canTerminal == true { openTerminal() } }
        case .overview, .newChat, .share, .knowledge, .find, .contextDetails:
            return AnyView(EmptyView())
        }
        return AnyView(Button {
            Haptics.tap()
            run()
        } label: {
            ThemedIcon(symbol)
                .font(compact ? Theme.Font.secondaryStrong : Theme.Font.heading)
                .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(Text(title))
        .accessibilityIdentifier("chat-pinned-\(action.rawValue)"))
    }
    @inline(never) func pinnedAgentCapsuleShortcut() -> AnyView {
        guard let action = pinnedAgentAction else { return AnyView(EmptyView()) }
        let title: String
        let symbol: String
        let run: () -> Void
        switch action {
        case .files:
            title = String(localized: "Files")
            symbol = SessionPane.files.symbol
            run = { withAnimation(Theme.Motion.standard) { pane = .files } }
        case .rename:
            title = String(localized: "Rename Agent")
            symbol = Theme.Icon.edit
            run = { if let session, session.canRename { renaming = session } }
        case .terminal:
            title = String(localized: "Terminal")
            symbol = Theme.Icon.terminal
            run = { if session?.canTerminal == true { openTerminal() } }
        case .overview, .newChat, .share, .knowledge, .find, .contextDetails:
            return AnyView(EmptyView())
        }
        return AnyView(ConversationTopBarCircleButton(
            symbol: symbol,
            label: title,
            id: "chat-pinned-\(action.rawValue)"
        ) {
            Haptics.tap()
            run()
        })
    }

    /// Unified two-line Agent title control inside `ConversationCapsuleTopBar` (`devChrome` and `sideHeader`),
    /// isolated in `@inline(never) -> AnyView` so Debug stack frames stay well below budget (`MainPagesStackTests`).
    @inline(never) func agentCapsuleCenter() -> AnyView {
        titleMenu(agentCapsuleTitleControl()).stackSegment()
    }

    @inline(never) func agentCapsuleTitleControl() -> AnyView {
        let link = model.connection.shown
        if style == .dev, let host, host.agents.count > 1 {
            return Menu {
                Section("Switch Agent") {
                    ForEach(host.agents) { s in
                        let agentTitle = s.displayTitle(preferTab: model.prefersHerdrTabName(for: s))
                        Button { if s.key != key { host.select(s.key) } } label: {
                            if s.key == key {
                                Label(agentTitle, systemImage: Theme.Icon.success)
                            } else {
                                Text("\(agentTitle) · \(s.state.label)")
                            }
                        }
                    }
                }
                if link != .online {
                    Button { showLink = true } label: { Label("Connection Details", systemImage: Theme.Icon.info) }
                } else if showsTitleOverview {
                    Button { overviewUI.openOverview() } label: { Label("Session overview [Session Overview]", systemImage: Theme.Icon.info) }
                }
            } label: {
                agentCapsuleTitleLabel(chevron: true)
            }
            .labelOnlyMenu()
            .tint(Color.primary)
            .accessibilityLabel("\(shownTitle), \(host.agents.count) agents, tap to switch")
            .accessibilityIdentifier("chat.title")
            #if DEBUG
            .modifier(UITestSessionProof(session: key.path))
            #endif
            .connectionDetails($showLink)
            .stackSegment()
        }
        if showsTitleOverview || link != .online {
            return Button {
                Haptics.tap()
                if link != .online { showLink = true } else { overviewUI.openOverview() }
            } label: {
                agentCapsuleTitleLabel(chevron: false)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(link != .online ? String(localized: "\(shownTitle), \(ConnectionLabel.text(link, hubRestarting: model.hubUpdate?.restarting == true)), view connection details") : String(localized: "\(shownTitle), view session info"))
            .accessibilityIdentifier("chat.title")
            #if DEBUG
            .modifier(UITestSessionProof(session: key.path))
            #endif
            .connectionDetails($showLink)
            .stackSegment()
        }
        return agentCapsuleTitleLabel(chevron: false)
            .accessibilityIdentifier("chat.title")
            #if DEBUG
            .modifier(UITestSessionProof(session: key.path))
            #endif
            .connectionDetails($showLink)
            .stackSegment()
    }

    @inline(never) func agentCapsuleTitleLabel(chevron: Bool) -> AnyView {
        let link = model.connection.shown
        return VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(spacing: Theme.Space.xs) {
                Text(shownTitle)
                    .font(Theme.Font.bodyStrong)
                    .foregroundStyle(Color.primary)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .fixedSize(horizontal: false, vertical: true)
                if style == .assistant || session?.assistant == true {
                    ConversationTopicsInlineBadge(key: key)
                }
                if chevron {
                    ThemedIcon(Theme.Icon.expand)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                }
            }
            ZStack(alignment: .leading) {
                if link != .online {
                    ConnectionLabel(phase: link, compact: true).transition(.opacity)
                } else if style == .dev, let s = session {
                    devCapsuleSubtitle(s).transition(.opacity)
                } else if !subtitle.isEmpty {
                    Text(subtitle)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                        .transition(.opacity)
                }
            }
            .animation(Theme.Motion.standard, value: link)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(.rect)
        .titleSaysLink()
        .stackSegment()
    }

    /// Second-line metadata inside the unified Agent capsule: status dot + concise state · location/branch ·
    /// optional model (omitted when the composer already shows it) · pure context percentage (`89%`).
    @inline(never) func devCapsuleSubtitle(_ s: Session) -> AnyView {
        let context = ContextUsage(s)
        let composerShowsModel = s.canSend && SessionModesMenu.title(s, setsModes: false) != nil
        let modelFallback: String? = composerShowsModel ? nil : SessionModes.modelName(s.shownModel)
        let branch = git?.branch?.trimmingCharacters(in: .whitespacesAndNewlines)
        return VisibleTimelineView(interval: 30) { now in
            let words = stateWords(s, now: now)
            let tabShown = host != nil || !model.siblings(of: key).isEmpty
            let machine = model.namedMachine(s.machineRef)?.title ?? s.machineID
            let rest = s.chatSubtitleParts(machine: machine, tabShown: tabShown, preferTab: preferHerdrTabName)
            let fullParts = subtitleParts(s, rest.full) + (branch.map { $0.isEmpty ? [] : [$0] } ?? [])
            let shortParts = subtitleParts(s, rest.short) + (branch.map { $0.isEmpty ? [] : [$0] } ?? [])
            let fullText = ConversationTopBarSubtitle.agent(
                stateWords: words,
                quietState: Self.quiet(s.state),
                locationParts: fullParts,
                contextPercent: context?.percentLabel,
                modelName: modelFallback
            )
            let shortText = ConversationTopBarSubtitle.agent(
                stateWords: words,
                quietState: Self.quiet(s.state),
                locationParts: shortParts,
                contextPercent: context?.percentLabel,
                modelName: modelFallback
            )
            let toneColor: Color = if s.state == .working || s.state == .needsYou || s.state == .unread {
                s.stateTone.text
            } else if context?.warns == true {
                Theme.cautionText
            } else {
                Color.secondary
            }
            HStack(spacing: Theme.Space.xs) {
                StatusDot(state: s.state, size: Theme.Size.dotS, waiting: s.waitsInBackground)
                FirstFitting {
                    Text(fullText)
                        .font(Theme.Font.caption)
                        .monospacedDigit()
                        .foregroundStyle(toneColor)
                        .lineLimit(1)
                    Text(shortText)
                        .font(Theme.Font.caption)
                        .monospacedDigit()
                        .foregroundStyle(toneColor)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                .firstFittingText(fullText)
            }
        }
        .stackSegment()
    }

    @inline(never) func agentCapsuleLeading(includeBack: Bool, compact: Bool) -> AnyView {
        let showBack = includeBack && !hidesBack && !railOpensSidebar
        return HStack(spacing: Theme.Space.xs) {
            if showBack {
                if backShowsList && split?.drawer == true {
                    AgentCapsuleDrawerFace(key: key, action: back)
                } else if backShowsList {
                    ConversationTopBarCircleButton(
                        symbol: backSymbol,
                        label: backLabel,
                        size: Theme.Size.wellL,
                        font: Theme.Font.bodyStrong,
                        action: back
                    )
                    .modifier(SidebarButtonID(active: true))
                    .overlay(alignment: .topTrailing) { SidebarWaitingBadge() }
                } else {
                    ConversationTopBarCircleButton(
                        symbol: backSymbol,
                        label: backLabel,
                        size: Theme.Size.wellL,
                        font: Theme.Font.bodyStrong,
                        action: back
                    )
                }
            }
            if includeBack, pane == .chat, let expand = host?.expand {
                ConversationTopBarCircleButton(
                    symbol: Theme.Icon.enlarge,
                    label: String(localized: "Full Screen"),
                    id: "task-detail.fullscreen"
                ) { expand(key) }
            }
            if let s = session, !s.assistant, (!compact || !showBack) {
                CodingAgentAvatar(session: s, side: Theme.Size.well, ringColor: Theme.pageBackground, decorative: true)
            }
        }
        .stackSegment()
    }

    @inline(never) func agentCapsuleTrailing(isCompact: Bool, includePinned: Bool) -> AnyView {
        HStack(spacing: isCompact ? Theme.Space.xs : Theme.Space.s) {
            if host != nil { hostedMarks }
            if includePinned && pane == .chat { pinnedAgentCapsuleShortcut() }
            if !isCompact && host == nil && pane == .chat && showsTitleOverview && model.connection.shown == .online {
                ConversationTopBarCircleButton(
                    symbol: Theme.Icon.info,
                    label: String(localized: "Session Info"),
                    id: "chat-top-info"
                ) {
                    Haptics.tap()
                    overviewUI.openOverview()
                }
            }
            moreMenu {
                ConversationTopBarCircleLabel(symbol: Theme.Icon.more)
            }
        }
        .stackSegment()
    }

    @inline(never) func sideHeaderCapsule() -> AnyView {
        let isCompact = horizontalSizeClass == .compact || pane != .chat
        return ConversationCapsuleTopBar(compact: isCompact) {
            agentCapsuleLeading(includeBack: false, compact: isCompact)
        } center: {
            agentCapsuleCenter()
        } trailing: {
            agentCapsuleTrailing(isCompact: isCompact, includePinned: false)
        }
        .stackSegment()
    }
    #endif

    @inline(never) func headerRowOne() -> AnyView {
        #if os(iOS)
        let isCompact = horizontalSizeClass == .compact || pane != .chat
        return ConversationCapsuleTopBar(compact: isCompact) {
            agentCapsuleLeading(includeBack: true, compact: isCompact)
        } center: {
            agentCapsuleCenter()
        } trailing: {
            agentCapsuleTrailing(isCompact: isCompact, includePinned: true)
        }
        .modifier(StatusBarRowMargins(least: Theme.Space.m))
        // A hosting sheet's grabber is over the row (#3255): it starts below it.
        .padding(.top, host?.closes == true ? Theme.Space.m : AssistantTopBar.topInset)
        .padding(.bottom, Theme.Space.xs)
        .stackSegment()
        #else
        // One container for the row's glass (back, ⋯): drawn together instead of as separate glasses.
        GlassGroup(spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                headerBack
                if pane == .chat, let expand = host?.expand { hostedExpandButton(expand) }
                Spacer(minLength: 0)
                titleButton
                Spacer(minLength: 0)
                // Hosted, the goal and a /loop or background work are small marks here, as in the folded bar:
                // the header stays one row (#3255).
                if host != nil { hostedMarks }
                // Files (a swipe to the left now quotes a message, #1058), the terminal (it comes up from the
                // bottom, TerminalCover) and Git are in ···: one button there (#1205).
                moreMenu {
                    ThemedIcon(Theme.Icon.more).font(Theme.Font.heading).dynamicTypeSize(...DynamicTypeSize.xxLarge).scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                        .contentShape(.circle)
                }
                .surface(interactive: true, in: .circle)
            }
        }
        .padding(.horizontal, Theme.Space.l)
        // A hosting sheet's grabber is over the row (#3255): it starts below it.
        .padding(.top, host?.closes == true ? Theme.Space.m : Theme.Space.xxs)
        .padding(.bottom, Theme.Space.sm)
        .stackSegment()
        #endif
    }


    /// The Agents header: back, title (with the state), the terminal and ⋯; under them, when there are any, the other
    /// agents of the space (a menu) and a /loop or background work. It folds into a slim bar as the list scrolls.
    var devChrome: some View {
        let header = ChromeHeader(chrome: chrome, allowPhoneStatusBarMark: host == nil, touched: { scratch.lastActivity = .now }) {
            VStack(spacing: 0) {
                // The bar: its two rows. In a screenshot the banner stands there instead (`ChromeBar`, #9508); the rows
                // under it stay in screenshots as on screen (#21246).
                VStack(spacing: 0) {
                    headerRowOne().modifier(StatusBarRowHeight())
                    // Row two, only when there is something for it. Hosted (a task's sheet, #3255) it is one agent's page:
                    // no strip of the space's tabs, and its activity is a mark in row one.
                    let hasActivity = host == nil && (session?.loop != nil || !(session?.background ?? []).isEmpty)
                    let tabs = host == nil && session?.spaceKey != nil
                    let mode = headerModeSession
                    let sides = self.sides
                    if tabs || hasActivity || mode != nil || !sides.isEmpty {
                        headerContextRow(tabs: tabs, activity: hasActivity, mode: mode, sides: sides)
                    }
                }
                .modifier(ChromeBar(chrome: chrome) { scratch.lastActivity = .now })
                // The goal it works toward (docs/integrations/agent-goal.md): a tap shows all of it.
                if host == nil, let goal = session?.goal { headerGoal(goal) }
                if hasWorkflows { headerWorkflows() }
                // What the agent said of its own work as it stopped (#3612): above the transcript, never inside it.
                if shownCloseout != nil { headerCloseout() }
                // The ports it listens on (its dev servers, docs/operations/ports.md): a tap opens the page.
                if let ports = session?.ports, !ports.isEmpty { headerPorts(ports) }
                if pane == .chat { headerStatus() }
            }
        } compact: {
            compactChrome.modifier(ChromeBar(chrome: chrome) { scratch.lastActivity = .now })
        }
        #if os(iOS)
        .sheet(item: $reviewRequest, onDismiss: handleReviewDismiss) { r in reviewPage(r) }
        #endif
        // Its side sessions' sheet, a side's page over it, and a landing that names a side (#7944). On the chain behind
        // AnyView: one more modifier on it would hold a second copy of the whole header on the page's stack, which an
        // unoptimized build lays out by value (`MainPagesStackTests`).
        return AnyView(header).modifier(SideSessionsPresentation(parent: key, on: host == nil, ui: sideUI))
    }


    /// The header's actions as system toolbar items, for the side column: back on top (a custom one, so it leaves files /
    /// Git for the chat first), then the panes, the terminal and ⋯. Each has a title as well as a symbol: the column
    /// shows the symbol, the overflow menu both. A root picked in the sidebar, with the sidebar folded, has the sidebar's
    /// button there instead (#8603, #11636): the system's Show Sidebar is removed on the roots' column, since iOS drew it
    /// in the bar's title row, which the chat removes, and did not draw it again on a root after a pop.
    @ToolbarContentBuilder var sideBarItems: some ToolbarContent {
        if !hidesBack && !systemBack && !railOpensSidebar {
            ToolbarItem(placement: .topBarLeading) {
                // A hosting sheet's ✕ Close, its pushed page's ‹ Back, the panes' ‹ Back (#2625): as the header's would be;
                // a root's Show Sidebar (`backSymbol`, `backLabel`).
                Button { back() } label: { Label(backLabel, systemImage: backSymbol) }
                    .modifier(SidebarButtonID(active: backShowsList))
            }
        }
        ToolbarItemGroup(placement: .topBarTrailing) {
            ForEach(sideButtons) { p in
                switch p {
                case .chat:
                    Button { withAnimation(Theme.Motion.standard) { pane = .chat } } label: { Label("Chat", systemImage: SessionPane.chat.symbol) }
                case .terminal:
                    Button { Haptics.tap(); openTerminal() } label: { Label("Terminal", systemImage: SessionPane.terminal.symbol).lineLimit(1) }
                default:
                    Button { Haptics.tap(); withAnimation(Theme.Motion.standard) { pane = p } } label: {
                        Label(paneBadges[p].map { String(localized: "\(p.title) (\($0))") } ?? p.title, systemImage: p.symbol)
                    }
                }
            }
            #if os(iOS)
            if pinnedAgentAction == .rename { pinnedAgentShortcut(compact: true) }
            #endif
            Menu { moreMenuItems } label: { Label("More", systemImage: Theme.Icon.more) }
        }
    }

    /// The side column's buttons between Back and ⋯, in order (back to the chat from a pane, the terminal, Git, Files),
    /// as many of them as stand clear of the Duo's tab bar under them (#9837, `TabSwitchLayout.pageButtons`): the leading
    /// ones; ⋯ has every one of them (`moreMenuItems`), so what has no room is still a tap away there.
    var sideButtons: [SessionPane] {
        var all: [SessionPane] = pane != .chat ? [.chat] : []
        #if os(iOS)
        let terminalOnBar = (headerVisibility(.terminal) ?? .pinned) == .pinned
        let filesOnBar = ((pane == .git ? workspaceLayout.choice(.workspaceBrowser) : nil)
                          ?? headerVisibility(.files) ?? .pinned) == .pinned
        let gitOnBar = workspaceLayout.shows(.workspaceGit)
        #else
        let terminalOnBar = true
        let filesOnBar = true
        let gitOnBar = true
        #endif
        if session?.canTerminal == true, terminalOnBar { all.append(.terminal) }
        all += panes.filter { (($0 == .git && gitOnBar) || ($0 == .files && filesOnBar)) && $0 != pane }
        let back = !hidesBack && !railOpensSidebar
        return Array(all.prefix(TabSwitchLayout.pageButtons(all.count, back: back, room: sideColumn?.room)))
    }


    var sideHeader: some View {
        let header = VStack(spacing: Theme.Space.xs) {
            if !composerTyping { sideHeaderRows }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.top, sideHeaderTopInset + AssistantTopBar.topInset)
        .padding(.bottom, Theme.Space.xs)
        .frame(maxWidth: .infinity)
        .background(alignment: .top) {
            #if os(iOS)
            DuoColumnTopFog(
                surfaceColor: Theme.pageBackground,
                solid: composerTyping ? Theme.Space.xs : nil,
                fade: composerTyping ? Theme.Space.l : Theme.Space.xl,
                opaqueSolid: !composerTyping
            )
            #else
            // The page's fog from the very top, so messages scrolling up do not show through the title.
            DuoColumnTopFog(surfaceColor: Theme.pageBackground, solid: nil, fade: Theme.Space.l, opaqueSolid: true)
            #endif
        }
        .animation(Theme.Motion.layout, value: composerTyping)
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { sideHeaderHeight = $0 }
        #if os(iOS)
        .sheet(item: $reviewRequest, onDismiss: handleReviewDismiss) { r in reviewPage(r) }
        #endif
        // Its side sessions' sheet, a side's page over it, and a landing that names a side (#7944). On the chain behind
        // AnyView: one more modifier on it would hold a second copy of the whole header on the page's stack, which an
        // unoptimized build lays out by value (`MainPagesStackTests`).
        return AnyView(header).modifier(SideSessionsPresentation(parent: key, on: host == nil, ui: sideUI))
    }

    @ViewBuilder var sideHeaderRows: some View {
        #if os(iOS)
        sideHeaderCapsule()
        #else
        titleButton
        #endif
        let hasActivity = session?.loop != nil || !(session?.background ?? []).isEmpty
        let tabs = host == nil && session?.spaceKey != nil
        let mode = headerModeSession
        let sides = self.sides
        if tabs || hasActivity || mode != nil || !sides.isEmpty { contextRow(tabs: tabs, activity: hasActivity, mode: mode, sides: sides) }
        if let goal = session?.goal { GoalBar(goal: goal) }
        workflowBar
        closeoutCard
        if let ports = session?.ports, !ports.isEmpty { SessionPortChips(machine: key.machineRef, ports: ports) }
        if pane == .chat {
            if host == nil {
                statusLine
            } else {
                hostedAgentStrip
            }
        }
    }

    /// The header's second row: the space's other agents on the left, taking the width there is, and this agent's /loop
    /// and background work as one pill held at the trailing end (there too without tabs), so neither moves when the
    /// other comes or goes. Its side sessions' chip leads the trailing group while it has any (#7944).
    func contextRow(tabs: Bool, activity: Bool, mode: Session?, sides: SideSessions = SideSessions()) -> some View {
        HStack(spacing: Theme.Space.m) {
            if tabs {
                SiblingTabs(current: key, select: switchTo, closed: closedAgent).frame(maxWidth: .infinity, alignment: .leading)
            } else {
                Spacer(minLength: 0)
            }
            // This agent's own: its /loop and background work, then its permission mode at the very end (under ⋯, #3719),
            // which stays put as the work comes and goes.
            if activity || mode != nil || !sides.isEmpty {
                HStack(spacing: Theme.Space.s) {
                    if !sides.isEmpty { SideSessionsChip(sides: sides) { sideUI.showList = true } }
                    if activity {
                        ActivityChips(loop: session?.loop, background: session?.background ?? []) { overviewUI.openOverview(focus: .background) }
                    }
                    if let mode { HeaderModeButton(session: mode, changing: modeChanging, allowSwitch: headerModeAllowSwitch, pick: requestMode).equatable() }
                }
            }
        }
    }


    /// The open header's ‹. Inside the row's glass container `noBackWhen` does not hide it: the container draws the
    /// button's glass and symbol itself, so a disabled ‹ that did nothing showed on every chat that is a split's first
    /// page: on the Mac (#1337), and on iPad / iPhone Duo open beside the list. The hidden one is an empty spot of its
    /// size, which keeps the title centered.
    @ViewBuilder var headerBack: some View {
        if hidesBack || railOpensSidebar {
            Color.clear.dynamicTypeSize(...DynamicTypeSize.xxLarge).scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
        } else if backShowsList && split?.drawer == true {
            // The Sidebar layout on a phone (#6332): the chat is the drawer's pick, not a page to go back from. The
            // persona's face opens the drawer, as on the conversation, with how many Agents need the user.
            #if os(iOS)
            ShellPersonaButton(id: "sidebar-drawer-button") { back() }
                .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .overlay(alignment: .topTrailing) { SidebarWaitingBadge() }
            #else
            headerBackButton
            #endif
        } else if backShowsList {
            // A root picked in the list, with the list closed (#8603): the sidebar's button (`backSymbol`) with how many
            // Agents need the user, as on the main conversation.
            headerBackButton
                .modifier(SidebarButtonID(active: true))
                .overlay(alignment: .topTrailing) { SidebarWaitingBadge() }
        } else {
            headerBackButton
        }
    }

    var headerBackButton: some View {
        Button { back() } label: {
            ThemedIcon(backSymbol).font(Theme.Font.heading).dynamicTypeSize(...DynamicTypeSize.xxLarge).scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.circle)
        }
        .buttonStyle(.plain)
        .surface(interactive: true, in: .circle)
        .accessibilityLabel(backLabel)
    }

    /// A hosting sheet's Full Screen beside its ✕ (#3743): the agent's full page instead of the sheet.
    func hostedExpandButton(_ expand: @escaping (SessionKey) -> Void) -> some View {
        Button { expand(key) } label: {
            ThemedIcon(Theme.Icon.enlarge).font(Theme.Font.heading).dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.circle)
        }
        .buttonStyle(.plain)
        .surface(interactive: true, in: .circle)
        .accessibilityLabel("Full Screen")
        .accessibilityIdentifier("task-detail.fullscreen")
    }


    /// A custom title: tapping it toggles the developer info card (instead of the system scroll-to-top).
    /// While the hub is out of reach the subtitle turns into a spinner and Connecting… (Telegram keeps the name and
    /// swaps the "online" line the same way); a tap then explains the link instead of opening the session info.
    var titleButton: some View { titleMenu(sessionTitleControl) }

    @ViewBuilder func titleMenu<Content: View>(_ control: Content) -> some View {
        #if os(iOS)
        if style == .dev, let session {
            control.contextMenu {
                AgentActionMenuReader(session: session, currentPane: pane, hosted: host != nil, showsSpace: openSpace != nil,
                                      sides: sides, usesHeaderPlacements: true, handlers: agentMenuHandlers)
            }
        } else { control }
        #else
        control
        #endif
    }

    @ViewBuilder var sessionTitleControl: some View {
        // Hosted for several agents (a task's): the title's ⌄ switches between them, and has the session's info too.
        // The switch stays while the hub is out of reach (its line then says so, and the menu explains the link).
        if style == .dev, let host, host.agents.count > 1 {
            Menu {
                Section("Switch Agent") {
                    ForEach(host.agents) { s in
                        let agentTitle = s.displayTitle(preferTab: model.prefersHerdrTabName(for: s))
                        Button { if s.key != key { host.select(s.key) } } label: {
                            if s.key == key {
                                Label(agentTitle, systemImage: Theme.Icon.success)
                            } else {
                                Text("\(agentTitle) · \(s.state.label)")
                            }
                        }
                    }
                }
                if model.connection.shown != .online {
                    Button { showLink = true } label: { Label("Connection Details", systemImage: Theme.Icon.info) }
                } else if showsTitleOverview {
                    Button { overviewUI.openOverview() } label: { Label("Session overview [Session Overview]", systemImage: Theme.Icon.info) }
                }
            } label: {
                titleLabel(chevron: true)
            }
            .labelOnlyMenu()
            .tint(Color.primary) // a title, not a button: the menu's accent tint would color it blue
            .accessibilityLabel("\(shownTitle), \(host.agents.count) agents, tap to switch")
            .accessibilityIdentifier("chat.title")
            #if DEBUG
            .modifier(UITestSessionProof(session: key.path))
            #endif
            .connectionDetails($showLink)
        } else {
            infoTitleButton
        }
    }

    /// The title over its second line; `chevron` adds the ⌄ of a title that switches agents.
    func titleLabel(chevron: Bool) -> some View {
        let link = model.connection.shown
        let devSession = style == .dev ? session.flatMap { $0.assistant ? nil : $0 } : nil
        return HStack(spacing: Theme.Space.s) {
            if let s = devSession {
                CodingAgentAvatar(session: s, side: Theme.Size.iconS, ringColor: Theme.pageBackground, decorative: true)
            }
            VStack(alignment: devSession != nil ? .leading : .center, spacing: Theme.Space.xxs) {
                HStack(spacing: Theme.Space.xs) {
                    Text(shownTitle).font(Theme.Font.heading).lineLimit(1).truncationMode(.tail)
                    if style == .assistant || session?.assistant == true {
                        ConversationTopicsInlineBadge(key: key)
                    }
                    if chevron {
                        ThemedIcon(Theme.Icon.expand).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
                    }
                }
                ZStack {
                    if link != .online {
                        ConnectionLabel(phase: link, compact: true).transition(.opacity)
                    } else {
                        HStack(spacing: Theme.Space.xs) {
                            if style == .dev, let s = session { devSubtitle(s) } else { Text(subtitle).lineLimit(1) }
                        }
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .transition(.opacity)
                    }
                }
                .animation(Theme.Motion.standard, value: link)
            }
        }
        // All the room between the round buttons on an iPhone; a readable cap on a wide page.
        .scaledFrame(maxWidth: Theme.Size.headerTitle)
        .contentShape(.rect)
        .titleSaysLink() // the shell's floating pill does not say Connecting… again under this title
    }

    var infoTitleButton: some View {
        let link = model.connection.shown
        return Group {
            if showsTitleOverview || link != .online {
                Button {
                    Haptics.tap()
                    if link != .online { showLink = true } else { overviewUI.openOverview() }
                } label: {
                    titleLabel(chevron: false)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(link != .online ? String(localized: "\(shownTitle), \(ConnectionLabel.text(link, hubRestarting: model.hubUpdate?.restarting == true)), view connection details") : String(localized: "\(shownTitle), view session info"))
            } else {
                titleLabel(chevron: false)
            }
        }
        .accessibilityIdentifier("chat.title")
        #if DEBUG
        .modifier(UITestSessionProof(session: key.path))
        #endif
        .connectionDetails($showLink)
    }

    /// A hosting page's part of ⋯ (#3255): what it is about (the session's own title when the page's differs, the
    /// page's note), its own actions, and the agent in the Agents page, where its space's other agents are.
    @ViewBuilder func hostedMenuItems(_ host: HostedChat) -> some View {
        let own = session?.displayTitle(preferTab: preferHerdrTabName) ?? ""
        let header = [own != title ? own : nil, host.note].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
        if header.isEmpty {
            hostedMenuActions(host)
        } else {
            Section(header) { hostedMenuActions(host) }
        }
        Divider()
    }

    @ViewBuilder func hostedMenuActions(_ host: HostedChat) -> some View {
        host.menu
        Button { host.openInAgents(key) } label: {
            Label("Open in Agents", systemImage: Theme.Icon.agents).lineLimit(1)
        }
    }

    /// Agents: the title's second line — the state (and for how long it has worked this turn), then where it runs.
    /// The state's words take its color; the place stays secondary. The tab's name is left out when the strip below
    /// shows the space's tabs (the selected one is this agent's; 2026-11-01 user request: it said it twice). Short of
    /// room the machine goes; the place always stays (cut short if it must), so the line keeps one shape whatever the state.
    func devSubtitle(_ s: Session) -> some View {
        VisibleTimelineView(interval: 30) { now in
            let words = stateWords(s, now: now)
            // Hosted (one agent's page, #3255) the line is status · machine · project: the tab's name would crowd the machine out.
            let tabShown = host != nil || !model.siblings(of: key).isEmpty
            let machine = model.namedMachine(s.machineRef)?.title ?? s.machineID
            let rest = s.chatSubtitleParts(machine: machine, tabShown: tabShown, preferTab: preferHerdrTabName)
            HStack(spacing: Theme.Space.xs) {
                StatusDot(state: s.state, size: Theme.Size.dotS, waiting: s.waitsInBackground)
                // Not ViewThatFits: that measured both lines again at every width of a window resize (#1337).
                FirstFitting {
                    subtitleLine(s, words, rest.full)
                    subtitleLine(s, words, rest.short) // truncates when it must
                }
                .firstFittingText(subtitleText(s, words, rest.full))
            }
        }
    }

    /// Quiet states (Seen, Not running) say nothing in words (2026-10-31 user request): the dot carries them, the line is where
    /// it runs. Needs You / Working N min / Unread still lead the line.
    func subtitleLine(_ s: Session, _ words: String, _ rest: [String]) -> some View {
        let parts = subtitleParts(s, rest)
        if Self.quiet(s.state) {
            return Text(parts.isEmpty ? words : parts.joined(separator: " · ")).foregroundStyle(.secondary).lineLimit(1)
        }
        let tail = parts.map { " · " + $0 }.joined()
        return (Text(words).fontWeight(.semibold)
            .foregroundStyle(s.state == .idle || s.state == .offline || s.state == .unknown ? Color.secondary : s.stateTone.text)
            + Text(tail).foregroundStyle(.secondary))
            .lineLimit(1) // FirstFitting picks by the ideal (one-line) width; the last one truncates
    }

    func subtitleParts(_ s: Session, _ rest: [String]) -> [String] {
        ([s.sourceSubtitle].compactMap { $0 } + rest).filter { !$0.isEmpty }
    }

    /// What `subtitleLine` says, as one string.
    func subtitleText(_ s: Session, _ words: String, _ rest: [String]) -> String {
        let parts = subtitleParts(s, rest)
        if Self.quiet(s.state) { return parts.isEmpty ? words : parts.joined(separator: " · ") }
        return ([words] + parts).joined(separator: " · ")
    }

    static func quiet(_ state: AgentState) -> Bool { state == .idle || state == .offline || state == .unknown }

    /// "Working 22 min" while a turn runs (minutes: the work line in the chat has the seconds), else the state's name.
    func stateWords(_ s: Session, now: Date) -> String {
        // Its turn ended and a workflow / background work keeps it going (#2935): 「工作中（后台）」, not the turn's time;
        // or all it runs only waits (#6045): 「后台等待中」.
        if s.isBackgroundWorking || s.waitsInBackground { return s.stateLabel }
        guard s.state == .working, status.isActive, case .turn(let t)? = store.blocks.last, let start = t.startedAt else { return s.state.label }
        let m = Int(now.timeIntervalSince(start)) / 60
        if m < 1 { return s.state.label }
        return s.state.label + " " + (m < 60 ? String(localized: "\(m) min [Chat View a38788]") : String(localized: "\(m / 60) hr \(m % 60) min"))
    }

    // The header's rows, each made in a function of its own (#24562): unoptimized, the header's builders reserved the
    // stack for every row at once (over 250 KB), the session page's deepest path (`MainPagesStackTests`). What shows,
    // and in which order, is unchanged.

    var showsTitleOverview: Bool {
        #if os(iOS)
        return style != .dev || (headerVisibility(.overview) ?? .pinned) == .pinned
        #else
        return true
        #endif
    }

    #if os(iOS)
    var headerShellPlacements: AppleShellPlacements {
        model.link(key.group)?.headerShellPlacements ?? AppleShellPlacements(scope: HubLink.placementScope)
    }
    var conversationPlacements: UIPlacementProjection? { headerShellPlacements.header }
    var workspaceLayout: SecondaryLayout<FileWorkspacePlacement> { SecondaryLayout(model.link(key.group)) }

    @ViewBuilder func workspaceShortcuts() -> some View {
        let showFiles = !sideBars && pane == .git && panes.contains(.files) && workspaceLayout.choice(.workspaceBrowser) == .pinned
        let showGit = !sideBars && pane != .git && panes.contains(.git) && workspaceLayout.choice(.workspaceGit) == .pinned
        let review = pane == .files && workspaceLayout.choice(.workspaceReview) == .pinned ? openReview : nil
        if showFiles || showGit || review != nil {
            HStack(spacing: Theme.Space.s) {
                if showFiles { workspaceTab(.files) }
                if showGit { workspaceTab(.git) }
                if let review {
                    Button { review(nil) } label: { Label("Review Changes", systemImage: Theme.Icon.reviewChanges) }
                }
            }
            .labelStyle(.iconOnly)
            .padding(.bottom, Theme.Space.s)
        }
    }

    func workspaceTab(_ target: SessionPane) -> some View {
        Button { withAnimation(Theme.Motion.standard) { pane = target } } label: {
            Label(target.title, systemImage: target.symbol)
        }
        .themedButton()
    }

    func headerVisibility(_ action: ConversationHeaderPlacement) -> UIPlacementVisibility? {
        headerShellPlacements.headerVisibility(action)
    }
    #endif

    var completedTurnSources: [String: [TurnWebSource]] {
        TurnSourcesExtractor.sourcesByAnswerID(from: store.blocks, excludingLiveTurnID: liveTurnID)
    }

    #if os(iOS)
    @inline(never) func turnSourcesStrip(_ answerID: String) -> AnyView {
        guard let sources = completedTurnSources[answerID], !sources.isEmpty else {
            return EmptyView().stackSegment()
        }
        return TurnSourcesRow(sources: sources) { url in link = LinkTarget(url: url) }
            .padding(.top, Theme.Space.xs)
            .stackSegment()
    }
    #endif

    /// Back: out of files / Git to the chat first, then off the page.
    /// The widest the conversation gets in standard measure on iPad: lines longer than this are hard to read.
    static let readableWidth: CGFloat = 760
    /// Expanded reading measure for unfolded iPhone Duo so collapsed-sidebar landscape uses available width cleanly.
    static let duoReadableWidth: CGFloat = 880

    /// Wide Width (1024 pt) only applies on regular non-phone screens (iPad); iPhone Duo's regular width stays below
    /// `duoReadableWidth` (880 pt), so showing the toggle on phone would be a no-op.
    nonisolated static func showsWideWidthToggle(isRegular: Bool, isPhone: Bool) -> Bool {
        isRegular && !isPhone
    }
    /// Opt-in wide reading measure on unfolded Duo / iPad (matches Web `VisualizationCard.WIDE_MAX`).
    static let wideReadableWidth: CGFloat = 1024
    /// Default direct-row gap. The phone reading layout overrides it for both drawing and measurement.
    nonisolated static let rowSpacing: CGFloat = Theme.Space.m
    /// The list's margin at its newest end (its top: the list is upside down): scrolled to the end, the newest message
    /// stands clearly off the footer, so the end reads as the end (#2016). It scrolls with the rows; a little way up
    /// they reach the footer as before.
    static let endRoom: CGFloat = Theme.Space.xl
    /// From the newest row's bottom to the footer's first row at the end: the rows' spacing (#1108) and `endRoom`; the
    /// end marker takes no room and the footer adds none. The first message of a new conversation is laid out with it
    /// before the chat takes over (`FirstMessagePending`, #1911).
    static let newestGap: CGFloat = newestGap(for: .off)
    static func newestGap(for layout: ChatLayout) -> CGFloat { layout.rowSpacing + endRoom }
    /// From the top of Persona's footer to its composer at the default text size: the capsule row's 8 pt margin, a 28 pt
    /// capsule and the footer's 12 pt (`AssistantActionBar`). Larger text makes the row taller, and the list then ends a
    /// little above the composer, where `FooterFog` is already solid.
    static let underDock: CGFloat = Theme.Space.xxl + Theme.Space.l
    /// The last of it, between the capsules and the composer: solid page in the fog, so nothing shows faintly there.
    static let underDockSolid: CGFloat = Theme.Space.m

    /// List overlap for a nonfloating footer (#3696). In Persona's chats, behind the capsule row over the
    /// composer, so the chat fades out behind the capsules instead of ending in a band of page above them; the newest end
    /// has that much more room, so at rest nothing is behind them. Returns 0 whenever `QuestionDock` or an expanded
    /// action-bar tray is showing (#22140), or where the footer starts with the composer itself (Agents chats, a
    /// subagent's transcript, a voice call), so neither the transcript bottom nor `↓` is occluded by a card.
    static func underFooterHeight(isAssistant: Bool, backgroundActivity: Bool, viewing: Bool,
                                  inVoiceCall: Bool, dockShowing: Bool, trayOpen: Bool) -> CGFloat {
        guard isAssistant, !backgroundActivity, !viewing, !inVoiceCall, !dockShowing, !trayOpen else { return 0 }
        return Self.underDock
    }

    struct ModeConfirm: Equatable {
        var mode: String
        var kind: SessionModes.Confirmation
    }

    /// Whether `target` has a real launch call or folded child card anchor in the parent chat's loaded transcript.
    /// Drives whether "Show in chat" is offered on `SubagentDetailPage`.
    func canShowSubagentInChat(_ target: SubagentOverview.Target) -> Bool {
        let lines = currentLines()
        switch target {
        case .embedded(_, let agent):
            guard let callID = agent.toolUseID, !callID.isEmpty else { return false }
            return ChatLines.hasCallTarget(callID, in: lines)
        case .session(let childKey):
            return ChildSessionLines.target(of: childKey, in: ChatLines.navigationLines(lines)) != nil
        }
    }

    /// Scrolls the parent chat to the launch call or folded child card for `target` ("Show in chat").
    func showSubagentInChat(_ target: SubagentOverview.Target) {
        switch target {
        case .embedded(_, let agent):
            if let callID = agent.toolUseID {
                jumpToCall(callID)
            }
        case .session(let childKey):
            jumpToChildSession(childKey)
        }
    }

    /// Expands the enclosing supervision/work group and `ChildSessionCard` for `childKey`, then scrolls the transcript
    /// directly to that real child card anchor.
    func jumpToChildSession(_ childKey: SessionKey) {
        guard let target = ChildSessionLines.target(of: childKey, in: ChatLines.navigationLines(currentLines())) else {
            Haptics.attention()
            return
        }
        var t = Transaction()
        t.disablesAnimations = true
        withTransaction(t) {
            if let sid = target.supervisionID { revealRecord(sid) }
            if !isOpen(target.groupID) {
                flipWork(target.groupID)
            }
        }
        model.requestRevealChild(childKey)
        userScrolled = true
        setFollow { $0.read() }
        Haptics.tap()
        let lineID = target.lineID
        land {
            try await Task.sleep(for: .milliseconds(160)) // allow popped detail transition + opened work steps to lay out
            withAnimation(Theme.Motion.standard) { position.scrollTo(id: lineID, anchor: .center) }
            try await Task.sleep(for: .milliseconds(250))
            quoteFlash = QuoteFlashMark(line: lineID)
        }
    }

    func back() {
        if pane != .chat { withAnimation(Theme.Motion.standard) { pane = .chat } } else if let host { host.leave() }
        else if backShowsList, let showList { showList.show() } else { dismissChat.action?() }
    }

    /// Resume in Terminal (#5521): the terminal comes up over the page and resumes the stopped Agent there (TerminalPanel's
    /// Resume Session, `session.start` with its id), so its progress, an error and then the Agent itself show in one place.
    func resumeInTerminal() {
        resumeOnOpen = true
        openTerminal()
    }

    /// The stopped line's Resume: as Resume in Terminal.
    var resumeHere: (() -> Void)? {
        resumeInTerminal
    }

    #if os(iOS)
    /// ⋯'s Resume in Terminal, as `Session.terminalResume(on:)` says: there for a stopped Agent, disabled with why where
    /// its computer has no terminal engine, gone otherwise (running, starting, an assistant's, a desktop app's).
    @ViewBuilder func resumeMenuItem(_ s: Session) -> some View {
        let machine = model.machine(s.machineRef)
        switch s.terminalResume(on: machine) {
        case .available:
            Button { resumeInTerminal() } label: { Label("Resume in Terminal", systemImage: Theme.Icon.resume).lineLimit(1) }
                .accessibilityIdentifier("chat-resume-terminal")
        case .noEngine:
            // The reason under the name, written as the mode menu's disabled Allow Everything: two `Text`s and the image
            // (a menu drops a `Label`'s second `Text`, and keeps a `Label`'s icon tinted while the row dims).
            Button {} label: {
                Text("Resume in Terminal")
                Text("No terminal engine on \(machine?.name ?? s.machineID)", comment: "Why Resume in Terminal is off: the computer enables no terminal engine")
                Theme.Icon.image(Theme.Icon.resume)
            }
            .disabled(true)
            .accessibilityIdentifier("chat-resume-terminal")
        case .hidden:
            EmptyView()
        }
    }
    #endif

    /// Terminal: it comes up from the bottom over the page.
    func openTerminal() {
        showTerminal = true
    }

    /// A swipe to the right goes back toward the chat (from Git to files, from files to the chat).
    func swipePane(forward: Bool) {
        guard style == .dev else { return }
        let order = panes.filter { $0 != .terminal }
        guard let i = order.firstIndex(of: pane) else { return }
        let j = forward ? i + 1 : i - 1
        guard order.indices.contains(j) else { return }
        Haptics.tap()
        withAnimation(Theme.Motion.standard) { pane = order[j] }
    }

    /// The slim bar's words: what the session is, as the open header, the web and Android name it (#3631). Where it runs
    /// is a tap away, on the open header's second line and in Session Info; the pane's name only off the chat.
    var shownTitle: String {
        style == .dev ? model.pendingAgentTitle(key) ?? title : title
    }

    var compactTitle: String {
        pane == .chat ? shownTitle : shownTitle + " · " + pane.title
    }

    /// A hub link asked for one of this chat's messages (AppModel.messageJump): the entry target from now; taken once.
    func takeMessageJump() -> Bool {
        guard let j = model.messageJump, j.key == key else { return false }
        model.messageJump = nil
        #if os(iOS)
        directionLinkRequest = nil
        #endif
        scratch.entryPages = 0
        #if os(iOS)
        if let source = j.starred {
            guard let api = model.api(key.group) else {
                model.toast = Toast(String(localized: "Couldn't check the original message. Try again."))
                return false
            }
            if viewing != nil { view(nil) }
            entry = .starred(j)
            checkedStar = nil
            Task {
                let result = await StarredStore.readOriginal(source, key: key, api: api)
                guard entry == .starred(j), shownKey == j.key, api.sameSettingsScope(as: model.api(key.group)) else { return }
                if result == .verified {
                    checkedStar = j.id
                    landEntry(currentLines())
                } else {
                    entry = nil
                    model.toast = Toast(result == .unavailable ? String(localized: "The original message is unavailable.") :
                        String(localized: "Couldn't check the original message. Try again."))
                }
            }
            return true
        }
        #endif
        if let card = j.card {
            entry = .card(card)
            return true
        }
        entry = .message(j.item)
        return true
    }

    /// A "Done" notification for this chat asked for its latest answer (AppModel.latestAnswerFor); taken once.
    func takeLatestAnswer() -> Bool {
        guard model.latestAnswerFor == key else { return false }
        model.latestAnswerFor = nil
        return true
    }

    func appeared() {
            ChatTrace.shared.note(shownKey, "open items=\(store.items.count) covered=\(store.covered)")
            #if DEBUG
            let id = shownKey.machineID + "/" + shownKey.sessionID
            Self.appearances[id, default: 0] += 1
            appearCount = Self.appearances[id, default: 0]
            ShellTrace.shared.note("chat appeared \(style == .assistant ? "assistant" : "agents") #\(appearCount)")
            #endif
            bindMenu()
            #if os(iOS)
            takeAgentMenuDestination()
            #endif
            if !entered { // only on entry: coming back from a full-screen cover must not move what you were reading
                entered = true
                if takeMessageJump() {
                    // opened from a hub link to one of its messages (#2696): that message, not the newest
                } else if style == .dev, session?.state == .unread || takeLatestAnswer() || Self.debugAsUnread {
                    entry = .latestAnswer // finished, not seen (or opened from its notification): the latest answer from its start
                } else if let saved = savedReadPosition() {
                    #if DEBUG
                    scratch.restoredLine = saved
                    #endif
                    entry = .line(saved) // where you left off (Persona's conversations too, #1666)
                }
                settleAtEnd()
                #if DEBUG && os(iOS)
                if style == .assistant, Self.debugEdgeScrub > 0 { Task { await showEdgeScrub(Self.debugEdgeScrub) } }
                #endif
            }
            if style == .dev { model.rememberAgentVisit(key) }
            #if DEBUG
            if UserDefaults.standard.bool(forKey: "openTerminalPane") { openTerminal() }
            if UserDefaults.standard.bool(forKey: "openSpaceFromChat") { // chat → its space page
                UserDefaults.standard.set(false, forKey: "openSpaceFromChat")
                Task {
                    try? await Task.sleep(for: .seconds(5)) // the session list may not be in yet
                    if let space = session?.spaceKey { openSpace?(space) }
                }
            }
            if UserDefaults.standard.bool(forKey: "showScrollToOldest") { // testing: flick toward the oldest, log progress
                Task {
                    try? await Task.sleep(for: .seconds(8))
                    userScrolled = true // as if dragged: older pages only load after the user took the list
                    setFollow { $0.read() }
                    var log: [String] = []
                    var y: CGFloat = chrome.offset
                    for step in 0..<20 {
                        y += 4000
                        withAnimation(.easeOut(duration: 1.5)) { scrollList(to: y) }
                        try? await Task.sleep(for: .seconds(2.5))
                        let s = model.chat(shownKey)
                        log.append("step \(step) offset=\(Int(chrome.offset)) target=\(Int(y)) items=\(s.items.count) rows=\(s.rows.count) first=\(s.items.first?.seq ?? 0) more=\(s.hasMore) loading=\(s.isLoadingOlder) follows=\(follow.follows) near=\(follow.near) ends=\(scratch.endJumps)")
                        y = max(y, chrome.offset)
                    }
                    if let dir = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask).first {
                        try? log.joined(separator: "\n").write(to: dir.appending(path: "oldest.txt"), atomically: true, encoding: .utf8)
                    }
                }
            }
            if UserDefaults.standard.bool(forKey: "showFoldProbe") { // folding keeps what you read in place: Documents/fold.txt
                Task { await foldProbe() }
            }
            if UnfoldTrace.enabled, UserDefaults.standard.bool(forKey: "showUnfoldLab") { // UNFOLD lines on the console
                Task { await unfoldLab() }
            }
            if UserDefaults.standard.bool(forKey: "showFreezeProbe") { // reading history holds still: Documents/freeze.txt
                Task { await freezeProbe() }
            }
            if UserDefaults.standard.bool(forKey: "showChatDump") { // what the chat holds, every 2 s: Documents/chat-dump.json
                Task {
                    let dir = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
                    while !Task.isCancelled {
                        let s = model.chat(shownKey)
                        let dump: [String: Any] = ["session": shownKey.sessionID, "covered": s.covered, "history": s.history ?? "",
                                                   "has_more": s.hasMore, "lines": currentLines().count, "visible": scratch.visibleLines.count,
                                                   "items": s.items.map { [$0.id, $0.seq, $0.kind.rawValue, $0.fullSize ?? 0] as [Any] }]
                        if let data = try? JSONSerialization.data(withJSONObject: dump) {
                            try? data.write(to: dir.appending(path: "chat-dump.json"), options: .atomic)
                        }
                        try? await Task.sleep(for: .seconds(2))
                    }
                }
            }
            #if os(iOS)
            if UserDefaults.standard.bool(forKey: "showJumpPerf") { Task { await jumpPerf() } } // the four jumps, measured (#5076)
            #endif
            if UserDefaults.standard.bool(forKey: "showAutoScroll") { // profiling: flicks through the history, frames counted
                Task {
                    try? await Task.sleep(for: .seconds(12)) // the history loads (-loadAll) and the page settles
                    // Sitting on the page first (a script may push hub updates meanwhile: /mock/churn), then the flicks.
                    FrameStats.shared.start()
                    try? await Task.sleep(for: .seconds(8))
                    FrameStats.shared.stop(label: "idle")
                    // Typing: a character every 120 ms into the draft, as the text field's binding writes it.
                    FrameStats.shared.start()
                    for i in 0..<40 {
                        model.drafts[key] = String(repeating: "字", count: i + 1) // i18n-ignore
                        try? await Task.sleep(for: .milliseconds(120))
                    }
                    model.drafts[key] = ""
                    FrameStats.shared.stop(label: "type")
                    // A reply streaming in (a script starts it as soon as frames-type.json is written: /mock/say).
                    FrameStats.shared.start()
                    try? await Task.sleep(for: .seconds(6))
                    FrameStats.shared.stop(label: "stream")
                    try? await Task.sleep(for: .seconds(2))
                    FrameStats.shared.start()
                    // Programmatic jumps: four of 3000 pt back into the history, then four back to the newest, as the chat
                    // jumps (`ChatJumpRun`), or with `-showSwiftUIJumps YES` as SwiftUI's animated scroll (before #5076).
                    var y: CGFloat = 0
                    for step in 0..<8 {
                        y = max(0, y + (step < 4 ? 3000 : -3000))
                        debugJump(to: y, seconds: 2.5)
                        try? await Task.sleep(for: .seconds(2.8))
                    }
                    FrameStats.shared.stop(label: "sweep")
                    // Short jumps, less than a screen: the whole way animates either way (frames-hop.json).
                    try? await Task.sleep(for: .seconds(1))
                    FrameStats.shared.start()
                    for step in 0..<8 {
                        y = max(0, y + (step < 4 ? 600 : -600))
                        debugJump(to: y, seconds: nil)
                        try? await Task.sleep(for: .seconds(1))
                    }
                    FrameStats.shared.stop(label: "hop")
                    // The same distance as a finger's glide: the list's own scroll view moved every display frame at
                    // 2000 pt/s (no SwiftUI state written), four seconds back into the history and four to the newest.
                    try? await Task.sleep(for: .seconds(2))
                    if let list = pin.list {
                        FrameStats.shared.start()
                        await ListGlide.run(list, seconds: 4, speed: 2000)
                        await ListGlide.run(list, seconds: 4, speed: -2000)
                        FrameStats.shared.stop(label: "glide")
                    }
                }
            }
            if UserDefaults.standard.bool(forKey: "showCompactChrome") { // folded, once the header has its height
                Task { try? await Task.sleep(for: .seconds(3)); chrome.fold(to: chrome.maxCollapse, animation: .smooth) }
            }
            if UserDefaults.standard.bool(forKey: "showShareCard") { // the share card of the latest answer
                Task {
                    try? await Task.sleep(for: .seconds(5))
                    let answer = model.chat(key).blocks.reversed().lazy.compactMap { b -> Item? in
                        if case .turn(let t) = b { t.answer?.answerItem } else { nil }
                    }.first
                    if let a = answer {
                        let items = model.chat(key).items
                        let text = a.kind == .visualization ? a.pageLabel : (a.text ?? "")
                        let shared = ReplyPage.withPageNames(text, reply: a, in: items)
                        menu.sharing = menu.shareMessage(text: text, isUser: false, date: a.ts,
                                                         sharedText: shared == text ? nil : shared)
                    }
                }
            }
            #if os(iOS)
            // `-showExport replies|all` (#9468): selecting with every reply (or every message) picked, then Export Image.
            if let what = UserDefaults.standard.string(forKey: "showExport") {
                Task {
                    try? await Task.sleep(for: .seconds(5))
                    let bars = currentLines().filter { Self.pickMark($0) }.compactMap { Self.pickBar($0) }.filter { what == "all" || !$0.isUser }
                    guard let first = bars.first else { return }
                    pick.start(first.id)
                    for b in bars.dropFirst() { _ = pick.toggle(b.id) }
                    exportPicks()
                }
            }
            #endif
            if UserDefaults.standard.bool(forKey: "showCloseAgent") { // the close confirmation, for screenshots
                Task { try? await Task.sleep(for: .seconds(3)); closing = session }
            }
            if UserDefaults.standard.bool(forKey: "showDeleteSession") { // Delete Chat's confirmation, for screenshots and UI tests
                UserDefaults.standard.set(false, forKey: "showDeleteSession") // once: the page appears again after Cancel
                Task { // once the session list is in (the chat can open before it)
                    for _ in 0..<30 {
                        try? await Task.sleep(for: .seconds(1))
                        if let s = session, s.canDelete { deleting = s; break }
                    }
                }
            }
            if UserDefaults.standard.bool(forKey: "openPreviewServers") { // `-openPreviewServers YES`: ⋯ › Preview's list (#150, screenshots)
                Task { try? await Task.sleep(for: .seconds(2)); if canPreview { previewing = true } }
            }
            if UserDefaults.standard.bool(forKey: "openAgentSharing"), style == .dev { // `-openAgentSharing YES`: ⋯ › Share (#24394, screenshots)
                Task {
                    for _ in 0..<40 where session == nil { try? await Task.sleep(for: .milliseconds(250)) }
                    try? await Task.sleep(for: .seconds(1))
                    if session?.assistant != true, session?.unlisted != true { sharingAgentSession = true }
                }
            }
            if let u = UserDefaults.standard.string(forKey: "openLinkURL").flatMap(URL.init(string:)) { // `-openLinkURL <url>`
                Task { try? await Task.sleep(for: .seconds(3)); actions.openLink(u) } // as a tap would: localhost is the machine's
            }
            if UserDefaults.standard.bool(forKey: "openFirstImage") {
                Task {
                    for _ in 0..<30 { // the cached copy drops images; wait for the hub's
                        try? await Task.sleep(for: .seconds(1))
                        let imgs = model.chat(key).items.compactMap(\.image)
                        if !imgs.isEmpty, debugImages == nil { debugImages = imgs; break }
                    }
                }
            }
            if UserDefaults.standard.bool(forKey: "showInfo") { overviewUI.openOverview() }
            // `-showAgentInfo YES`: an Agent chat's own overview sheet (`-showInfo` also opens the assistant's, which is mounted too).
            if UserDefaults.standard.bool(forKey: "showAgentInfo"), session?.assistant != true { overviewUI.openOverview() }
            if UserDefaults.standard.bool(forKey: "openTodoDetail") { showTodoDetail = true }
            // `-openSendMessage <text>`: refusals (SendSafety). Once per launch: the chat appears, goes and appears again
            // while the app starts (three times in 0.2 s), and each one wrote the message anew, with its own id
            // (ConnectionTests saw it reach the hub three times; a message the user writes is written once).
            if let t = UserDefaults.standard.string(forKey: "openSendMessage"), !Self.debugSent {
                Self.debugSent = true
                // `-openSendDelay <s>`: later (ConnectionTests sends while the hub is down)
                let delay = UserDefaults.standard.object(forKey: "openSendDelay") != nil ? UserDefaults.standard.double(forKey: "openSendDelay") : 3
                Task { try? await Task.sleep(for: .seconds(delay)); model.sendNow(key, text: t) }
            }
            if let p = UserDefaults.standard.string(forKey: "openPane").flatMap(SessionPane.init(rawValue:)) {
                if p == .terminal { openTerminal() } else { pane = p } // the terminal comes up over the page (in its place on the Mac)
            }
            if let f = UserDefaults.standard.string(forKey: "openFilePath") {
                // Once the session is known (its cwd resolves a relative path) and the push is over: a sheet asked for
                // during the push is dropped (a fresh install, FileViewerUITests).
                Task {
                    for _ in 0..<40 where session == nil { try? await Task.sleep(for: .milliseconds(250)) }
                    try? await Task.sleep(for: .seconds(1))
                    // `-openFileLine <n>`: at that line, as a message's `path:n` opens it.
                    let line = UserDefaults.standard.object(forKey: "openFileLine") != nil ? UserDefaults.standard.integer(forKey: "openFileLine") : nil
                    file = FileRef(group: key.group, machineID: key.machineID, path: f, cwd: session?.cwd, line: line)
                }
            }
            if let id = UserDefaults.standard.string(forKey: "openAgent") { // `-openAgent <agent id>`: that subagent
                Task {
                    try? await Task.sleep(for: .seconds(4))
                    if let a = session?.subagents?.first(where: { $0.id == id }) { view(a) }
                }
            }
            if UserDefaults.standard.bool(forKey: "showOldest") { // the start of what is loaded (with -showFromSeq: that turn's top)
                Task {
                    try? await Task.sleep(for: .seconds(5))
                    userScrolled = true
                    setFollow { $0.read() }
                    position.scrollTo(edge: .bottom)
                }
            }
            if UserDefaults.standard.bool(forKey: "jumpEnd") { // what tapping the ↓ arrow does, from the top
                Task {
                    try? await Task.sleep(for: .seconds(6))
                    userScrolled = true
                    position.scrollTo(edge: .bottom) // the oldest end of the flipped list
                    try? await Task.sleep(for: .seconds(4))
                    jumpToEnd()
                }
            }
            if UserDefaults.standard.bool(forKey: "showMenu") { // the long-press bar on the last answer, for screenshots
                Task {
                    try? await Task.sleep(for: .seconds(UserDefaults.standard.bool(forKey: "loadAll") ? 40 : 6))
                    let from = UserDefaults.standard.integer(forKey: "showFromSeq")
                    let answers = model.chat(key).blocks.compactMap { b -> ChatRow? in if case .turn(let t) = b { t.answer } else { nil } }
                    let last = from > 0
                        ? answers.first { $0.answerItem.map { $0.seq > from } ?? false }
                        : answers.last
                    menu.anchor = CGPoint(x: 160, y: 30)
                    menu.selected = last?.id
                }
            }
            if let what = UserDefaults.standard.string(forKey: "showRewind") { // Rewind on the second-to-last message of yours: bar / ask / run
                Task {
                    try? await Task.sleep(for: .seconds(6))
                    let users = model.chat(key).blocks.flatMap { b -> [Item] in
                        guard case .turn(let t) = b else { return [] }
                        return t.users.compactMap { if case .user(let i) = $0 { i } else { nil } }
                    }
                    guard let pick = users.dropLast().last ?? users.last else { return }
                    if what == "ask" {
                        menu.rewinding = RewindAsk(id: pick.id, text: pick.text ?? "")
                    } else if what == "run" { // what Rewind Chat Only does, through the hub
                        menu.rewind?(pick.id, pick.text ?? "", .conversation)
                    } else {
                        menu.anchor = CGPoint(x: 260, y: 20)
                        menu.selected = pick.id
                    }
                }
            }
            if UserDefaults.standard.bool(forKey: "loadAll") {
                Task {
                    try? await Task.sleep(for: .seconds(3))
                    while model.chat(key).hasMore { await model.loadOlder(key) }
                    try? await Task.sleep(for: .seconds(1))
                    if UserDefaults.standard.integer(forKey: "showFromSeq") == 0 { position.scrollTo(edge: .bottom) } // oldest end
                }
            }
            #endif
    }

    /// Simulator automation: `-openAllWork YES` shows every work line unfolded (screenshots of the expanded state).
    #if DEBUG
    static let foldProbe = UserDefaults.standard.bool(forKey: "showFoldProbe") || UserDefaults.standard.bool(forKey: "showFreezeProbe")
    /// `-showBlankLanding YES`: every landing is thrown past the end of the list and its first look finds nothing drawn,
    /// as on the page of #1386, for `mendBlankLanding` to bring back (`ChatReenterTests`). (Thrown alone, the list comes
    /// back inside its content by itself, somewhere else, with rows drawn.)
    static let blankLanding = UserDefaults.standard.bool(forKey: "showBlankLanding")
    /// `-showMissingRow YES`: drops the newest reply once from the drawn-row check after scrolling away from an offline
    /// queued message so UI tests can deterministically verify `mendMissingRow` rebuild and reading-position restoration (#22618).
    static let simulateMissingRow = UserDefaults.standard.bool(forKey: "showMissingRow")
    /// `-showAsUnread YES`: open the chat as if its answer had not been seen (where it lands).
    static let debugAsUnread = UserDefaults.standard.bool(forKey: "showAsUnread")
    /// `-showSwiftUIJumps YES`: the chat's jumps animate SwiftUI's scroll position, as before #5076, to measure the two
    /// ways in one build (`-showAutoScroll`'s sweep and hops).
    static let swiftUIJumps = UserDefaults.standard.bool(forKey: "showSwiftUIJumps")
    /// `-showEdgeScrub N`: Persona's conversation opens the right-edge navigator on the Nth newest message the user typed
    /// and keeps it open (screenshots of the new conversation layout, #1666).
    static let debugEdgeScrub = UserDefaults.standard.integer(forKey: "showEdgeScrub")
    #else
    static let debugAsUnread = false
    static let swiftUIJumps = false
    #endif

    #if DEBUG && os(iOS)
    /// `-showJumpPerf YES` (#5076): the chat's animated jumps through a long answer, three of each, every one measured
    /// (Documents/frames-jump-<kind>-<n>.json): ↓ from 8000 pt into the history (`end`), a message sent from there
    /// (`send`), from the newest end to a quote of the longest answer (its start, `quote`), to the oldest tool call
    /// (`call`) and to the oldest line on screen, as the navigator goes (`near`). With `-showSwiftUIJumps YES` as before.
    /// Documents/jump-perf.txt says where each one left the list.
    func jumpPerf() async {
        try? await Task.sleep(for: .seconds(12)) // the history loads and the page settles
        let dir = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
        var log: [String] = []
        defer { try? log.joined(separator: "\n").write(to: dir.appending(path: "jump-perf.txt"), atomically: true, encoding: .utf8) }
        let items = model.chat(shownKey).items
        guard let list = pin.list,
              let answer = items.filter({ $0.role == "assistant" && $0.kind == .text }).max(by: { ($0.text?.count ?? 0) < ($1.text?.count ?? 0) }),
              let call = items.first(where: { $0.kind == .toolUse && $0.toolUseID != nil })?.toolUseID else {
            return log.append("jump-perf: no list, answer or call")
        }
        func reading(at y: CGFloat) async { // as a finger leaves the list there
            PagePerf.touchers[ObjectIdentifier(pin)]?(list, true)
            list.setContentOffset(CGPoint(x: list.contentOffset.x, y: ChatJumpRun.newest(list) + y), animated: false)
            try? await Task.sleep(for: .milliseconds(300))
            PagePerf.touchers[ObjectIdentifier(pin)]?(list, false)
            try? await Task.sleep(for: .seconds(2))
        }
        func atNewest() async {
            setFollow { $0.follow() }
            scrollToEnd()
            try? await Task.sleep(for: .seconds(2))
        }
        func measure(_ kind: String, _ n: Int, _ act: () -> Void) async {
            let y0 = list.contentOffset.y
            FrameStats.shared.start()
            act()
            try? await Task.sleep(for: .seconds(1.5))
            FrameStats.shared.stop(label: "jump-\(kind)-\(n)")
            log.append("\(kind) \(n): from \(Int(y0 - ChatJumpRun.newest(list))) to \(Int(list.contentOffset.y - ChatJumpRun.newest(list))) pt from the newest end, at newest \(scratch.atNewest)")
        }
        for n in 1...3 {
            await reading(at: 8000)
            await measure("end", n) { jumpToEnd() }
            await reading(at: 8000)
            await measure("send", n) { log.append("sent \(model.sendNow(shownKey, text: "第 \(n) 次：再核对一遍"))") } // i18n-ignore
            await atNewest()
            await measure("quote", n) { _ = jumpToQuoted(ContextRef(kind: "quote", title: "", url: "", text: "", msg: answer.id)) }
            await atNewest()
            await measure("call", n) { jumpToCall(call) }
            await atNewest()
            let shown = Set(scratch.drawnLines)
            if let near = currentLines().first(where: { shown.contains($0.id) })?.id {
                await measure("near", n) { jumpToLine(near) }
            }
            await atNewest()
        }
        try? Data().write(to: dir.appending(path: "jump-perf-done"))
    }

    func showEdgeScrub(_ n: Int) async {
        try? await Task.sleep(for: .seconds(4)) // the chat loaded and settled
        let marks = navigationMarks()
        guard scrub.open(marks, height: scratch.listFrame.height, top: headerRoom, at: 0) else { return }
        scrub.pick(max(0, marks.count - n))
    }
    #endif

    static var debugOpenSupervision: Bool {
        #if DEBUG
        UserDefaults.standard.bool(forKey: "showSupervisionOpen")
        #else
        false
        #endif
    }

    static var debugOpenAll: Bool {
        #if DEBUG
        UserDefaults.standard.bool(forKey: "openAllWork")
        #else
        false
        #endif
    }

    /// `-showPlanSheet YES`: the chat opens with its plan sheet up (screenshots).
    static var debugPlanSheet: Bool {
        #if DEBUG
        UserDefaults.standard.bool(forKey: "showPlanSheet")
        #else
        false
        #endif
    }

    /// `-showRunsOpen YES`: every run of tool chips starts open, for screenshots of the steps in it.
    static var debugOpenRuns: Bool {
        #if DEBUG
        UserDefaults.standard.bool(forKey: "showRunsOpen")
        #else
        false
        #endif
    }

    /// Simulator automation: `-showFromSeq N` renders from the turn holding the user message with that seq
    /// (scrolling a long lazy history to a turn drifts while rows above size themselves).
    static func debugTrim(_ blocks: [ChatBlock]) -> [ChatBlock] {
        #if DEBUG
        let seq = UserDefaults.standard.integer(forKey: "showFromSeq")
        if seq > 0, let i = blocks.firstIndex(where: { b in
            if case .turn(let t) = b { return t.users.contains { if case .user(let u) = $0 { u.seq == seq } else { false } } }
            return false
        }) {
            var end = i + 1 // plus work background tasks woke the agent for right after it
            while end < blocks.count {
                if case .turn(let t) = blocks[end], !t.users.isEmpty { break } // up to the next message: recaps too
                end += 1
            }
            var out = Array(blocks[i..<end]) // near the newest end: no long scroll to reach it
            // `-dropUsers YES`: hide that turn's messages so its process row and answer fit one screenshot.
            if UserDefaults.standard.bool(forKey: "dropUsers"), case .turn(var t) = out[0] { t.users = []; out[0] = .turn(t) }
            return out
        }
        #endif
        return blocks
    }

    /// Quote puts the message over the box as a quote that goes with the next message (#986); Edit replaces the draft
    /// with your old message.
    func bindMenu() {
        menu.shows(key, viewing: viewing, readOnly: backgroundActivity)
        menu.quote = { [model, key] text, id, isUser, part in
            let from = isUser ? String(localized: "Me") : (model.session(key)?.agentLabel ?? "Claude")
            let quote = ContextRef.quote(text, from: from, msg: id, part: part)
            guard let quotes = ContextRef.adding(quote, to: model.composerContexts[key] ?? []) else { return }
            withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.state) { model.composerContexts[key] = quotes }
            model.composerFocus = key // ready to type the reply, as in Telegram
        }
        let putIntoComposer: (String) -> Void = { [model, key] in model.putIntoComposer(key, $0) }
        menu.edit = putIntoComposer
        menu.viewingHistory = { [editBranches, model, key] in editBranches.viewingHistory || model.latest(key)?.unlisted == true }
        let eligibility: (Item, [Item], ChatStore) -> RewindEditEligibility = { [model, key] item, items, chatStore in
            // Sending now (or rewinding) is Working; a message waiting in this phone's outbox is Queued (#22457, the web's rule).
            let localSending = chatStore.pending.contains { $0.state == .sending } || model.rewinding.contains(key)
            let localQueued = chatStore.pending.contains { $0.state == .waiting }
            return RewindEditEligibility.evaluate(
                session: model.session(key),
                item: item,
                items: items,
                viewerRole: "full",
                localSending: localSending,
                localQueued: localQueued
            )
        }
        let eligibilityForItem: (String) -> RewindEditEligibility? = { [model, key] itemID in
            let chatStore = model.chat(key)
            let items = chatStore.items
            guard let item = items.first(where: { $0.id == itemID }) else { return nil }
            return eligibility(item, items, chatStore)
        }
        menu.editEligibility = eligibilityForItem
        #if os(iOS)
        menu.shortcutEligibility = { [model, key] item in
            let chatStore = model.chat(key)
            let items = chatStore.items
            // ChatStore keeps transcript items in sequence order. Search directly for this line.
            var low = items.startIndex
            var high = items.endIndex
            while low < high {
                let middle = low + (high - low) / 2
                if items[middle].seq < item.seq { low = middle + 1 }
                else { high = middle }
            }
            let line = items[low...].prefix { $0.seq == item.seq }
            guard let current = line.first(where: { $0.id == item.id }) else { return nil }
            return eligibility(current, Array(line), chatStore)
        }
        #endif
        menu.editByID = { [model, key, editBranches] itemID, fallbackText in
            let chatStore = model.chat(key)
            let items = chatStore.itemsWithBranchGroups
            guard let session = model.session(key), let item = items.first(where: { $0.id == itemID }),
                  let eligibility = eligibilityForItem(itemID) else {
                putIntoComposer(fallbackText)
                return
            }
            if eligibility.actionLabel == .editAsNew {
                putIntoComposer(fallbackText)
                return
            }
            guard eligibility.actionLabel == .edit else { return }
            guard eligibility.canEditInPlace else {
                let reason = eligibility.blockReason?.localizedLabel ?? String(localized: "Not supported [Rewind Edit]")
                Haptics.attention()
                model.toast = Toast(String(localized: "Can't edit right now (\(reason))."))
                return
            }
            if item.fullSize != nil, let api = model.api(key.group) {
                Task { @MainActor in
                    let full = try? await api.fullItem(key, id: item.id).text
                    let latestItems = model.chat(key).itemsWithBranchGroups
                    editBranches.beginEdit(key: key, item: item, items: latestItems, session: session,
                                           store: model.chat(key), eligibility: eligibility, fullText: full)
                }
            } else {
                editBranches.beginEdit(key: key, item: item, items: items, session: session,
                                       store: chatStore, eligibility: eligibility)
            }
        }
        menu.fork = { [model, key] itemID in
            Task {
                guard let new = await model.fork(key, at: itemID), model.session(key)?.assistant != true else { return }
                switchTo(new) // the Agents chat changes agents in place
            }
        }
        menu.canFork = { [model, key] in model.session(key)?.canFork == true }
        menu.rewind = { [model, key] itemID, text, restore in
            Task { await model.rewind(key, items: model.chat(key).items, at: itemID, text: text, restore: restore) }
        }
        menu.rewindBlock = { [model, key] in
            model.rewinding.contains(key) ? String(localized: "Rewinding") : Rewind.block(model.session(key))
        }
        menu.rewindItemBlock = { [model, key] itemID in
            if model.rewinding.contains(key) { return String(localized: "Rewinding") }
            guard let eligibility = eligibilityForItem(itemID) else { return Rewind.block(model.session(key)) }
            return eligibility.canRewind ? "" : (eligibility.blockReason?.localizedLabel ?? Rewind.block(model.session(key)))
        }
        menu.rewindOffer = { [model, key] in Rewind.offer(model.session(key)) }
        menu.rewindsToPoint = { [model, key] itemID, item in
            guard let session = model.session(key), session.capabilities?.rewindAnyPoint == true else { return nil }
            guard itemID.contains("#"), !itemID.hasPrefix("line"), !model.rewinding.contains(key),
                  let item = item ?? model.chat(key).items.first(where: { $0.id == itemID }) else { return false }
            return RewindPoint.evaluate(session: session, item: item, entry: [item]).canRewind
        }
        menu.session = { [model, key] in model.session(key) }
        menu.items = { [model, key] in model.chat(key).items }
        menu.source = { [model, key] in
            let s = model.session(key)
            return [s?.spaceName, s?.slotLabel].compactMap { $0 }.joined(separator: " › ")
        }
        #if os(iOS)
        // Forward (#3807): the pressed message as a forward, to the picker.
        menu.forward = { [model, key, weak menu = menu] bar in
            guard let menu else { return }
            var draft = Self.forwardDraft(bar, key: key, model: model, menu: menu)
            draft.selects = true
            let placement = model.link(key.group)?.messageShellPlacements.messages
            if placement?.deviceVisibility(of: MessageFooterPlacement.shareImage.id) != nil { draft.share = nil }
            menu.forwarding = draft
        }
        // Select Messages (#9468): the long-press bar's row starts selecting with the pressed message picked; a reply's
        // questions are its turn's messages from the user's side (Include Questions).
        menu.select = { [pick] id in
            let target = Self.pickTargetID(for: id, in: currentLines()) ?? id
            Keyboard.dismiss()
            withAnimation(Theme.Motion.standard) { pick.start(target) }
        }
        menu.selectable = { id in Self.pickTargetID(for: id, in: currentLines()) != nil }
        pick.readQuestions = { [model, key] in PickQuestions.map(model.chat(key).blocks) }
        #endif
    }

    /// A user's line: a bubble, or what stands for it (a message from a source, one Persona injected, a loop's tick, a peer's).
    @ViewBuilder func userRow(_ i: Item, showsSource: Bool, hidesPrompt: Bool, compactSourceLabel: String?) -> some View {
        if botmuxMode == .decoded, i.botmux?.isInbound == true {
            BotmuxMessagesView(item: i).equatable()
        } else if let source = MessageSource.of(i) {
            SourceMessage(item: i, source: source, showsSource: showsSource, hidesPrompt: hidesPrompt,
                          compactLabel: compactSourceLabel).equatable()
        } else if let n = Injected.of(i) {
            // Persona's message for the model: one line in its place, never its words (docs/protocol/protocol.md「Messages injected by Persona」).
            InjectedLine(item: i, injected: n, conversation: style == .assistant ? shownKey.sessionID : nil)
        } else if (i.text ?? "").hasPrefix("/loop") {
            LoopTickRow(item: i)
        } else if let from = i.from {
            PeerMessage(item: i, from: from)
        } else if let edit = editBranches.activeEdit, edit.itemID == i.id {
            InPlaceEditBubble(
                text: Binding(
                    get: { editBranches.activeEdit?.draftText ?? edit.draftText },
                    set: { editBranches.activeEdit?.draftText = $0 }
                ),
                quotes: edit.payload.quotes,
                confirmNotice: edit.confirmNotice,
                turnsAfter: edit.turnsAfter,
                backgroundTurnsAfter: edit.backgroundTurnsAfter,
                hasImages: edit.payload.hasImages,
                branchChanged: edit.branchChanged,
                submitting: edit.submitting,
                error: edit.error,
                canSubmit: edit.canSubmit,
                onCancel: { editBranches.cancelEdit() },
                onSubmit: {
                    Task {
                        await editBranches.submitEdit(
                            model: model,
                            items: store.itemsWithBranchGroups,
                            currentHistory: store.history,
                            currentTailID: store.items.last?.id
                        )
                    }
                }
            )
        } else {
            let opening = externalOpening(i)
            let switcher = branchProjection.switchers[i.id]
            let group = switcher.flatMap { s in
                store.itemsWithBranchGroups.first(where: { $0.branchGroup?.groupID == s.groupID })?.branchGroup
            }
            UserBubble(
                item: i,
                external: opening?.source,
                opener: opening?.opener,
                branchSwitcher: switcher,
                onBranchPrev: group.map { g in
                    { invalidateScrollWork(); editBranches.navigateVersion(group: g, delta: -1, key: shownKey, model: model) }
                },
                onBranchNext: group.map { g in
                    { invalidateScrollWork(); editBranches.navigateVersion(group: g, delta: 1, key: shownKey, model: model) }
                },
                cardReplyPlace: scratch.cardReplyPlaces[i.id]
            ).equatable()
        }
    }

    @ViewBuilder func rowView(_ row: ChatRow, isLatest: Bool, live: Bool, showsSource: Bool = true,
                                     hidesPrompt: Bool = false, compactSourceLabel: String? = nil,
                                     replyModel: ReplyModel? = nil, showsPageShortcuts: Bool = true) -> some View {
        switch row {
        case .user(let i):
            userRow(i, showsSource: showsSource, hidesPrompt: hidesPrompt, compactSourceLabel: compactSourceLabel)
                .chatMark("chat.user." + i.id)
        case .assistant(let i):
            VStack(alignment: .leading, spacing: 0) {
                if botmuxMode == .decoded, i.botmux?.kind == "reply" {
                    BotmuxMessagesView(item: i).equatable().chatMark("chat.answer." + i.id)
                } else {
                    AssistantText(item: i).equatable().chatMark("chat.answer." + i.id)
                }
                if let replyModel { ReplyModelLabel(model: replyModel, itemID: i.id).equatable() }
                ReplyUsageFooter(item: i)
            }
        case .thinking(let i):
            if style == .dev && live { ThinkingRow(item: i) }
        case .tools(let steps):
            // Only a linked message's rows (`linkedDirectionMessage`, never live) reach here with tools: a chat's tool
            // rows are always in a turn's work line (`ChatBlock.build`).
            AssistantToolsRow(steps: steps)
        case .notice(let i): NoticeRow(item: i)
        case .recap(let i): RecapCard(item: i)
        case .page(let i):
            VStack(alignment: .leading, spacing: Theme.Space.flush) {
                ReplyPageCard(item: i, showsShortcuts: showsPageShortcuts).equatable().chatMark("chat.answer." + i.id)
                if let replyModel { ReplyModelLabel(model: replyModel, itemID: i.id).equatable() }
                ReplyUsageFooter(item: i)
            }
        case .backgroundFold: EmptyView()
        case .image(let i):
            if let p = i.image {
                if i.role == "user" {
                    let row = HStack { Spacer(minLength: 60); Base64Image(payload: p).scaledFrame(maxWidth: Theme.Size.box240) }
                    row
                        .messageLongPress(id: i.id) { row }
                        .messageActionBar(id: i.id, text: "", isUser: true, date: i.ts, starItem: i)
                } else {
                    HStack { Base64Image(payload: p).scaledFrame(maxWidth: Theme.Size.box240) }
                }
            }
        }
    }
}

struct ChatSkeleton: View {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var on = false
    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.l) {
            ForEach(0..<5, id: \.self) { i in
                RoundedRectangle(cornerRadius: Theme.Radius.control)
                    .fill(on ? Theme.Fill.chip : Theme.Fill.well)
                    .scaledFrame(width: [220, 300, 180, 260, 140][i], height: Theme.Size.markS)
                    .frame(maxWidth: .infinity, alignment: i == 0 ? .trailing : .leading)
            }
        }
        .onAppear { if !reduceMotion { withAnimation(.easeInOut(duration: 0.9).repeatForever()) { on = true } } }
    }
}

/// The session's live terminal, come up from the bottom over the page (Terminal, or the terminal button of a reply): all
/// of the screen goes to it — no title, no tabs — under a slim bar that drags it back down (a tap on its handle or its
/// Close too), there in every state, a session that isn't running included (#4328).
/// Its size does not change with anything around it but the keyboard (a new size is a resize of the pane it drives).
/// A plain terminal opened from Terminals renames its tab from the bar's ⋯ (#6996), the same prompt as its row's.
struct TerminalCover: View {
    @Environment(\.dismiss) private var dismiss
    let key: SessionKey
    var switchTo: ((SessionKey) -> Void)?
    /// Resume in Terminal (#5521): resume the stopped Agent as the terminal comes up.
    var resumeOnOpen = false
    /// Rename… in the bar's ⋯: the tab, and what saves a new name (true once the computer took it). Nil: the bar keeps
    /// its settings button (an Agent's terminal: its chat's ⋯ renames it).
    var rename: Rename? = nil
    @State private var offset: CGFloat = 0
    @State private var renaming: TabRename.Target?
    /// The name saved here, which the next Rename… starts from.
    @State private var renamed: String?

    struct Rename {
        var target: TabRename.Target
        var save: (TabRename.Target, String) async -> Bool
    }

    /// The slim bar's drag, close and rename, apart from `body`: inline, the visionOS build gives up type-checking it.
    private var grab: TerminalGrab {
        TerminalGrab(
            dragged: { offset = max(0, $0) },
            released: { distance, predicted in
                if distance > 140 || predicted > 420 { close() } else { withAnimation(.spring(duration: 0.3)) { offset = 0 } }
            },
            close: close,
            rename: rename.map { r in { renaming = current(r) } })
    }

    /// How much the page under it is dimmed: less as the terminal goes down.
    private var dim: Double {
        let down: CGFloat = min(offset / 500, 1)
        return Double(0.4 * (1 - down))
    }

    var body: some View {
        TerminalPanel(key: key, switchTo: switchTo, resumeOnOpen: resumeOnOpen, grab: grab)
            .padding(.horizontal, Theme.Space.xs)
            .padding(.bottom, Theme.Space.xxs)
            .offset(y: offset)
            .background {
                // The page shows through, dimmed less as the terminal goes down.
                Color.black.opacity(dim).ignoresSafeArea()
            }
            .accessibilityAction(.escape) { close() } // VoiceOver's scrub, as on any sheet (#4328)
            .renameTerminalAlert($renaming) { t, name in
                guard let rename else { return }
                let before = renamed
                renamed = TabRename.cleaned(name)
                Task { if !(await rename.save(t, name)) { renamed = before } }
            }
    }

    private func current(_ r: Rename) -> TabRename.Target {
        var t = r.target
        if let renamed { t.name = renamed }
        return t
    }

    private func close() { dismiss() }
}

#if os(iOS)
/// Compact persona face drawer trigger inside an Agent chat's capsule top bar; delegates to `ShellPersonaButton`.
private struct AgentCapsuleDrawerFace: View {
    let key: SessionKey
    let action: () -> Void

    var body: some View {
        ShellPersonaButton.capsule(
            id: "sidebar-drawer-button",
            key: key,
            machineID: key.machineID,
            action: action
        )
        .overlay(alignment: .topTrailing) { SidebarWaitingBadge() }
    }
}
#endif
