import Foundation
import Observation
import PersonaKit
import SwiftUI
import UIKit
import UserNotifications
import PersonaWire


@Observable
final class AppModel {
    static let shared: AppModel = {
        NativeStateMigration.prepare()
        let model = AppModel()
        InboxStore.bindAfterLaunch(to: model)
        return model
    }()

    #if os(iOS)
    /// Only the enabled, visible iPhone Main Chat installs a receiver for live reply items.
    @ObservationIgnored weak var replySpeech: ReplySpeechTurns?
    /// A watch may resend old items as ordinary live pushes before its subscription page arrives.
    @ObservationIgnored var pendingSpeechBacklog: Set<SessionKey> = []
    #endif

    /// Every hub paired and the groups they form (HubStore, docs/protocol/multi-hub.md). Changed only through the group
    /// functions (HubLinks.swift), which save it (`saveRegistry`).
    var registry: HubRegistry
    #if os(iOS)
    @ObservationIgnored lazy var workoutReports = WorkoutReports.shared
    /// The personal to-dos page's copy on this phone, on this model's own disk in a test.
    @ObservationIgnored lazy var keptTodos = stateFolder.map { PersonalTodosKept(folder: $0) } ?? .shared
    #endif
    /// The keychain could not be read at launch (before the first unlock after boot): `registry` is empty because it is
    /// unknown, not because nothing is paired. Nothing is written until it reads (`retryRegistry`).
    @ObservationIgnored var registryUnreadable = false
    @ObservationIgnored let readHubRegistry: () -> HubStore.Loaded
    @ObservationIgnored let hubSelectionDefaults: UserDefaults
    @ObservationIgnored let placeDefaults: UserDefaults
    #if os(iOS)
    let phoneChats: PhoneChatResume
    #endif
    var usesPhoneChats: Bool {
        #if os(iOS)
        phoneChats.enabled
        #else
        false
        #endif
    }
    /// The credentials upgrade in flight (upgradeCredentials).
    @ObservationIgnored var credentialsUpgrade: Task<Void, Never>?
    /// The overview section a chat opens on once, as it appears (a completion notice's View, #25811): read and cleared
    /// by that chat (`takeOverviewRequest`). Not observed: no view redraws for it.
    @ObservationIgnored var overviewRequest: (key: SessionKey, focus: SessionOverviewSection)?

    func requestOverview(_ key: SessionKey, focus: SessionOverviewSection) { overviewRequest = (key, focus) }

    func takeOverviewRequest(for key: SessionKey) -> SessionOverviewSection? {
        guard let r = overviewRequest, r.key == key else { return nil }
        overviewRequest = nil
        return r.focus
    }
    /// Pairing tokens this launch traded for the device's own, to that token (DeviceCredentialTrade): a socket or a
    /// pairing link still on one goes on with the device's.
    @ObservationIgnored var tradedTokens: [String: String] = [:]
    /// What a Settings disconnect is signing this device out of (HubSignOut.swift); nil when none runs.
    var hubSignOut: HubSignOutScope?
    /// One per group, in the registry's order; the demo's alone in Demo Mode.
    var links: [HubLink] = [] {
        didSet {
            #if os(iOS)
            for gone in oldValue where !links.contains(where: { $0 === gone }) { gone.updateQuestionReadPairings([]) }
            #endif
            syncHerdrTabNameGroups()
        }
    }
    /// Hub groups whose `use_herdr_tab_name` setting is enabled (#13899). Only mutates when the set changes,
    /// so ordinary session pushes and heartbeats never redraw views that read it.
    var herdrTabNameGroups: Set<String> = []
    /// Hub groups whose `hide_agent_introduced_unread` setting is enabled.
    var hideAgentIntroducedUnreadGroups: Set<String> = []
    /// The group hub-level pages show (`selectHub`); the first group when it is not one of them.
    var hubGroup: String
    /// The hub-level group's hub (what Persona, Inbox and the hub's settings talk to); nil when not paired.
    var config: ServerConfig? { hub?.config }
    /// Persona's looks (docs/apple/persona.md): the chosen one, what the hub offers, the packages on the phone.
    let personas: PersonaStore
    /// Appearance preferences (interface style, theme color, text size, light/dark scheme, and app icon).
    let appearance: AppearanceStore
    /// Throttled snapshot persistence and cold-start restoration.
    @ObservationIgnored let snapshots = SnapshotStore()
    /// Session index, side-session fold state, and bounded per-key `@Observable` cell caches.
    @ObservationIgnored let sessionRegistry = SessionRegistry()
    /// Pending interaction cards, per-session interaction cells, occurrence ordering, and card-session lookup state.
    let interactionStore = InteractionStore()
    /// Active terminal live-stream handlers, capability checks, and input/control dispatch.
    @ObservationIgnored let terminalStreams = TerminalStreamCoordinator()
    /// Word lookup through a `text_lookup` extension (#10977, docs/apple/ios.md "Word lookup (text_lookup)"): inert until
    /// the hub-level hub says one answers.
    @ObservationIgnored lazy var textLookup = TextLookupModel(deps: .init(
        api: { [weak self] in self?.api }, features: { [weak self] in self?.hubFeatures ?? [] }))
    /// Which paths conversations mention are there on their machines (only those are linked).
    let filePresence = FilePresence()
    /// Which machine ports links point at are listening (docs/operations/ports.md).
    let portPresence = PortPresence()
    /// The hub-level group's socket (its state for the pages about the hub); every group has its own (`links`).
    var live: LiveConnection { hub?.live ?? idleLive }
    /// What each group's addresses came to when last tried (#11390): Connection Details' lines.
    let addressBoard = HubAddressBoard()
    @ObservationIgnored let idleLive = LiveConnection()
    /// What the titles say about the links (Waiting for Network / Connecting… / Updating…).
    let connection: ConnectionStatus
    /// Starts of SSH → Persona Link switches made here, kept across machine-page remounts until the hub list catches up.
    let linkSwitches = MachineLinkSwitchStore()
    /// The hub's receipts for the sends this app waits on (`SendReceiptStore`).
    let sendReceipts = SendReceiptStore()
    /// The machines. A heartbeat, a list that differs only in `lastSeen` (on every push of a busy hub), is stored
    /// without telling who read `machines`: a body that reads them for anything else ran again on every push (the
    /// Agents list, #1495; every row through its menu, #10231). What shows `lastSeen` reads `lastSeen(_:)`.
    var machines: [Machine] {
        get {
            access(keyPath: \.machines)
            return machineStore
        }
        set {
            let heartbeatOnly = Self.sameApartFromHeartbeat(newValue, machineStore)
            if heartbeatOnly {
                if newValue != machineStore { machineHeartbeat &+= 1 }
                machineStore = newValue
            } else {
                withMutation(keyPath: \.machines) { machineStore = newValue }
                let names = ManagerComputerNames.grouped(newValue)
                if names != managerComputerNamesByGroup { managerComputerNamesByGroup = names }
            }
            machinesNow = machineStore
            linkSwitches.reconcile(machineStore)
            let choices = machineStore.map(MachineChoice.init)
            if choices != machineChoices { machineChoices = choices }
            if !heartbeatOnly { saveSnapshot() }
        }
    }
    @ObservationIgnored private var machineStore: [Machine] = []
    var managerComputerNamesByGroup: [String: ManagerComputerNames] = [:]
    /// Paired computer names for `group`'s hub, updating when a computer is renamed.
    func managerComputerNames(for group: String) -> ManagerComputerNames {
        managerComputerNamesByGroup[group] ?? .init()
    }
    /// Assistant views use the paired names from their hub and update when a computer is renamed.
    var managerComputerNames: ManagerComputerNames {
        guard let group = hub?.group else { return .init() }
        return managerComputerNames(for: group)
    }
    /// Moves on each heartbeat: what `lastSeen(_:)` observes instead of `machines`.
    private var machineHeartbeat = 0

    /// When the hub last heard from a machine, observed through the heartbeat (`machines` is not told of it).
    func lastSeen(_ ref: MachineRef) -> Date? {
        _ = machineHeartbeat
        return machinesNow.first { $0.id == ref.id && $0.group == ref.group }?.lastSeen
    }

    /// The same machines but for when the hub last heard from them (`lastSeen`).
    nonisolated static func sameApartFromHeartbeat(_ a: [Machine], _ b: [Machine]) -> Bool {
        a.count == b.count && zip(a, b).allSatisfy { x, y in
            guard x.lastSeen != y.lastSeen else { return x == y }
            var y = y
            y.lastSeen = x.lastSeen
            return x == y
        }
    }
    /// `machines` for a page that can be kept hidden behind another (`allSessions(inFront:)`): watched only in front.
    func machines(inFront: Bool) -> [Machine] { inFront ? machines : machinesNow }
    /// `machine(_:)` for a page that can be kept hidden behind another (`machines(inFront:)`).
    func machine(_ ref: MachineRef, inFront: Bool) -> Machine? {
        machines(inFront: inFront).first { $0.id == ref.id && $0.group == ref.group }
    }
    /// The machines as menus list them (name, icon): changes only when one is added, removed or renamed.
    var machineChoices: [MachineChoice] = []
    /// `machines` without watching it, as `sessionsNow`: for `namedMachine(_:)` / `namedMachines`.
    @ObservationIgnored var machinesNow: [Machine] = []
    /// Unobserved mirror of `sessionsByMachine` for per-cell lookups (`codexThread(replacing:paneID:)`) so creating a
    /// cell on first read never registers `sessionsByMachine` on the calling view's observation graph (#48751).
    @ObservationIgnored var sessionsByMachineNow: [MachineRef: [Session]] = [:]
    /// Every machine's sessions as the hub sent them, side sessions too. The lists and every count read `allSessions`,
    /// where a side session is folded into its parent's chat (`sessionsChanged`); a session's own page looks it up by key.
    var sessionsByMachine: [MachineRef: [Session]] = [:] {
        didSet {
            sessionsByMachineNow = sessionsByMachine
            sessionsChanged(from: oldValue)
        }
    }

    #if DEBUG
    @ObservationIgnored var sessionsChangedFastPathCount = 0
    #endif

    /// What follows a change of the lists, the one place they land: folded once (`SideFold`, #7944; never in a view's
    /// body, docs/apple/performance.md P4/P5), then the index, the cells the views watch, the counts and the snapshot.
    func sessionsChanged(from previous: [MachineRef: [Session]]? = nil) {
        if let previous, trySessionsChangedFastPath(from: previous) {
            return
        }
        var raw = sessionsByMachine.values.flatMap { $0 }
        var groups = Set(links.lazy.filter(\.foldsSides).map(\.group))
        #if DEBUG
        // `-showSideSessions …`: sample side sessions under the open session, for screenshots (`SideSessionSamples`).
        sessionRegistry.sampleSides = []
        if let samples = SideSessionSamples.rows(raw) {
            raw += samples.rows
            groups.insert(samples.group)
            sessionRegistry.sampleSides = samples.rows
        }
        #endif
        // A paged window (`roots=1`) holds no side: the ones the child index read for an open parent fold in too, so its
        // chip and sheet list them and a side's page finds its row (#7944).
        var indexedSides: [Session] = []
        if !groups.isEmpty {
            let read = childIndex.heldNow.values.flatMap { $0 }.filter { groups.contains($0.group) && SideFold.isSideRow($0) }
            if !read.isEmpty {
                let held = Set(raw.map(\.key))
                indexedSides = read.filter { !held.contains($0.key) }
                raw += indexedSides
            }
        }
        let fold = SideFold.fold(raw, groups: groups)
        sessionRegistry.sideFoldGroups = groups
        sessionRegistry.sideFold = fold
        if fold.listed != allSessions { allSessions = fold.listed }
        sessionsNow = allSessions
        let going = DockAgent.going(scoped(allSessions))
        if going != goingAgents { goingAgents = going }
        let lists = AssistantLists(allSessions, group: hub?.group ?? "", shown: assistantShown)
        if lists != assistantLists { assistantLists = lists }
        var index: [SessionKey: Session] = [:]
        for (machine, sessions) in sessionsByMachine {
            for session in sessions {
                let key = SessionKey(group: machine.group, machineID: machine.id, sessionID: session.sessionID)
                if index[key] == nil {
                    index[key] = session
                    chats[key]?.updateSendFeedback(session, previous: sessionRegistry.index[key])
                }
            }
        }
        #if DEBUG
        for s in sessionRegistry.sampleSides where index[s.key] == nil { index[s.key] = s }
        #endif
        for s in indexedSides where index[s.key] == nil { index[s.key] = s }
        // Folded & cross-machine child rows stay out of `allSessions` (never leaking into the Agents list), while
        // joining `sessionIndex` so opening a subagent detail page or answering its card resolves its live metadata.
        // Preserve full detail fields if `sessionIndex` already held a `summary=0` row for an open child session.
        for rows in childIndex.heldNow.values {
            for s in rows where index[s.key] == nil {
                index[s.key] = s.preservingDetails(from: sessionRegistry.index[s.key])
            }
        }
        // Keep open history in the page index only. Any real list row wins.
        for key in Array(subscribers.keys) + [openChat, visibleSession, currentStore].compactMap({ $0 }) where index[key] == nil {
            if let row = sessionRegistry.index[key], row.isArchivedAgent || row.unlisted { index[key] = row }
        }
        sessionRegistry.index = index
        if interactionStore.hasAnyInteractionsOrGroups {
            refreshInteractionCells()
        }
        #if os(iOS)
        if let replySpeech { replySpeech.sessionChanged(index[replySpeech.key]) }
        #endif
        // A row leaves the batch when seen or when the outbox finds new work (#22027).
        if !batchSeenPending.isEmpty {
            batchSeenPending = batchSeenPending.filter { seenOutbox.marks[$0] != nil && index[$0]?.needsSeen() == true }
        }
        // A row the Agents list showed unseen and seen since, here or elsewhere, keeps its place (#12514).
        if !shownThisVisit.isEmpty { holdNotedSeen(Array(shownThisVisit.keys)) }
        sessionRegistry.syncAllCells(
            allSessions: allSessions,
            resolveCodexThread: { self.resolveCodexThread(replacing: $0, paneID: $1) },
            liveBySpace: Self.liveBySpace,
            sameForTheirPages: Self.sameForTheirPages
        )
        dropSpentUltracodeAsks()
        refreshChildFolds()
        countBadges()
        saveSnapshot()
        resolveProvisionalChat()
    }

    /// O(1) fast path when `sessionsByMachine` is unchanged or only a single non-assistant, non-side session changed
    /// tick/preview fields (`rev`, `updatedAt`, `lastText`, `activityAt`) without affecting folds, dock pills, badges,
    /// assistant lists, or watched spaces. Falls back to full `sessionsChanged()` for any structural or state edit.
    func trySessionsChangedFastPath(from previous: [MachineRef: [Session]]) -> Bool {
        let currentGroups = Set(links.lazy.filter(\.foldsSides).map(\.group))
        guard currentGroups == sideFoldGroups else { return false }
        switch SessionIncrementalUpdate.classify(from: previous, to: sessionsByMachine, foldsSidesGroups: currentGroups) {
        case .unchanged:
            #if DEBUG
            sessionsChangedFastPathCount += 1
            #endif
            return true
        case .singleUpdate(let old, let new):
            let key = new.key
            guard sessionIndex[key] != nil else { return false }
            // Folded parents carry rolled-up side state, pending count, children rollup, and newest-side timestamp
            // in `allSessions`; never overwrite a folded row with a raw hub session on the O(1) fast path.
            if sideFold.rollups[key] != nil || sideFold.sides[key] != nil || sideFold.unreadSummaries[key] != nil
                || (old.children?.sides ?? 0) > 0 || (new.children?.sides ?? 0) > 0 {
                return false
            }
            let oldParent = ChildSessions.parentKey(old)
            let newParent = ChildSessions.parentKey(new)
            guard oldParent == newParent else { return false }
            sessionIndex[key] = new
            chats[key]?.updateSendFeedback(new, previous: old)
            if let listedIdx = allSessions.firstIndex(where: { $0.key == key }) {
                if allSessions[listedIdx] != new {
                    allSessions[listedIdx] = new
                }
                sessionsNow = allSessions
            }
            if let parent = newParent, sessionRegistry.hasChildFoldCell(for: parent) {
                refreshChildFold(parent)
            }
            if sessionRegistry.hasChildFoldCell(for: key) {
                refreshChildFold(key)
            }
            if ultracodeAsks[key] != nil {
                dropSpentUltracodeAsks()
            }
            #if os(iOS)
            if let replySpeech, replySpeech.key == key { replySpeech.sessionChanged(new) }
            #endif
            sessionRegistry.syncFastPathLineCell(new)
            saveSnapshot()
            #if DEBUG
            sessionsChangedFastPathCount += 1
            #endif
            return true
        case .fullRebuild:
            return false
        }
    }

    /// The lists are folded again when a hub's hello says it folds side sessions now, or no longer.
    func refoldSides() {
        if Set(links.lazy.filter(\.foldsSides).map(\.group)) != sideFoldGroups { sessionsChanged() }
    }
    /// The side-session fold of the lists as they are now (`SideFold`, #7944).
    var sideFold: SideFold.Result { sessionRegistry.sideFold }
    /// The groups whose hub folds side sessions, as the lists were last folded for.
    var sideFoldGroups: Set<String> { sessionRegistry.sideFoldGroups }

    var allSessions: [Session] = []
    /// The Persona conversations (`assistantConversations`, `archivedConversations`).
    var assistantLists = AssistantLists([], group: "")
    /// The agents waiting for the user or working, as the main conversation's dock shows them (#1113): set only when
    /// what a pill shows changes, so the dock is not drawn again by every push.
    var goingAgents: [DockAgent] = []
    /// `allSessions` without watching it: for an action when it is tapped (the @ menu, the next agent), not for a view.
    /// A view reading `allSessions` is drawn again by every push about any agent; only the lists of agents may
    /// (`AllSessionsReadersTests`).
    @ObservationIgnored var sessionsNow: [Session] = []
    /// `allSessions` for a page that can be kept hidden behind another (the Mac's sections, `MacPageStack`): watched
    /// while the page is in front; behind another page, the list as it is now and not watched, so a hidden page is not
    /// drawn again by every push. Pass the page's `tabIsActive`: the page is drawn again when it comes to the front.
    func allSessions(inFront: Bool) -> [Session] { inFront ? allSessions : sessionsNow }
    var sessionIndex: [SessionKey: Session] {
        get { sessionRegistry.index }
        set { sessionRegistry.index = newValue }
    }
    /// Sessions a Branch to New Chat is being made from (fork): a second tap waits for the first.
    @ObservationIgnored var forking: Set<SessionKey> = []
    /// Continue in a New Chat's op id per session, kept until the hub answers so a retry is the same start.
    @ObservationIgnored var continuing: [SessionKey: UUID] = [:]
    /// Sessions a Rewind to Here is running in (#2915): the node drives Claude's /rewind, up to a minute and a half.
    var rewinding: Set<SessionKey> = []
    /// Maximum entries kept per observation cell dictionary for inactive keys before LRU eviction runs.
    /// Active sessions (open, visible, subscribed, retained chats, or sessions with pending cards) are never evicted.
    static let maxCachedCells = 256
    var cellCacheLimit: Int {
        get { sessionRegistry.cellCacheLimit }
        set {
            sessionRegistry.cellCacheLimit = newValue
            interactionStore.cellCacheLimit = newValue
        }
    }
    /// Pending interactions by `uid` (the hub's id, with the group for another group).
    var interactions: [String: Interaction] { interactionStore.interactions }
    /// Kept rows as the counts read them for waiting sessions: through the cards' resolver, without the ones the hub no
    /// longer has or that are directory-hidden.
    func waitingRows(_ rows: [Session], reading session: (SessionKey) -> Session?) -> [Session] {
        rows.compactMap { interactionStore.cardSessionsGone.contains($0.key) ? nil : session($0.key) ?? $0 }.filter { $0.hiddenByDirectory != true }
    }
    /// `directoryVisibleInteractions` with a resolver the caller reads the same pass with.
    func directoryVisibleInteractions(reading session: (SessionKey) -> Session?) -> [Interaction] {
        aggregatePendingInteractions.filter { session($0.sessionKey)?.hiddenByDirectory != true }
    }
    /// Pending cards' sessions no list holds, from an exact lookup each (#8584).
    var cardSessionRows: [SessionKey: Session] { interactionStore.cardSessionRows }
    /// When each group's whole list of pending interactions was last asked for (`NotificationWithdrawal.stale`).
    var interactionsListedAt: [String: Date] {
        get { interactionStore.interactionsListedAt }
        set { interactionStore.interactionsListedAt = newValue }
    }
    /// Interactions ended locally (answered, cancelled or gone), by `uid` (#1688, #1521).
    var endedInteractionIDs: Set<String> {
        get { interactionStore.endedInteractionIDs }
        set { interactionStore.endedInteractionIDs = newValue }
    }
    /// The terminal dialogs of several questions this device answers in, by session (#2970, ScreenStepsLogic).
    var screenTrails: [SessionKey: ScreenTrail] {
        get { interactionStore.screenTrails }
        set { interactionStore.screenTrails = newValue }
    }
    /// A screen card answered in such a dialog, shown greyed until the next card of the dialog comes.
    var screenMoves: [SessionKey: ScreenMove] {
        get { interactionStore.screenMoves }
        set { interactionStore.screenMoves = newValue }
    }
    /// What question cards show while their answers are on the way, or after one failed (#6279).
    var answerAttempts: AnswerAttempts { interactionStore.answerAttempts }
    /// Questions the assistant answered for the user, oldest first (#544).
    var delegatedAnswers: [DelegatedAnswer] { interactionStore.delegatedAnswers }
    /// What the user changed an answer to, by `uid`.
    var reanswered: [String: [String: String]] { interactionStore.reanswered }
    /// What the app's timed waits sleep on (`settleSend`'s wait for a transcript copy): the wall clock. The shared sync
    /// replay's own (`SyncClock`), so that a case's minutes take none.
    @ObservationIgnored var clock: any Clock<Duration> = ContinuousClock()
    /// Where the snapshot and the outbox are kept (`StateCache`): the app's Caches/state (nil), or a folder of a test's
    /// own, so that its model starts from what the test wrote, not from what the simulator's app saved (#1637).
    let stateFolder: URL?
    let navigationCounts: NavigationCounts
    #if DEBUG
    /// Unit tests: the client every group's requests go to (`FakeHub.client`) instead of the paired hubs'.
    @ObservationIgnored var apiForTests: APIClient?
    /// Unit tests: the socket and the requests of every link made from now on (`makeLink`) go to these, not to Demo
    /// Mode's hub, which is one for the whole process: several models side by side, each a device of its own (the
    /// shared sync scenarios with two devices, `SyncDevice`).
    @ObservationIgnored var linkHooksForTests: (transport: APIClient.Transport, socket: () -> LocalSocket)?
    /// Unit tests: every group's link counts as up (true) or down (false) without a socket (`isLive`, the outbox's sends).
    @ObservationIgnored var linksUpForTests: Bool?
    /// Unit tests: the app's voice call (`VoiceCalls.shared` otherwise), whose call to Persona keeps its group's tunnels
    /// open in the background (`callTunnelGroup`).
    @ObservationIgnored var voiceCallsForTests: VoiceCalls?
    /// Unit tests: what the route's health probes answer (`HubRoute.healthCheck` otherwise), for the route picker, a
    /// tunnel group's direct check and its restore race (#11390).
    @ObservationIgnored var routeCheckForTests: HubRoute.Check?
    /// Unit tests: overrides for `pair(_ link:)` (health inspect, REST client, hello verification, registry persistence, #19592).
    @ObservationIgnored var pairingInspectForTests: HubRoute.Inspect?
    @ObservationIgnored var pairingClientForTests: ((ServerConfig) -> APIClient)?
    @ObservationIgnored var pairingHelloForTests: (@Sendable (ServerConfig) async throws -> HubHello)?
    @ObservationIgnored var saveRegistryForTests: ((HubRegistry) -> Void)?
    /// Unit tests: what the address lines tell Developing Persona's tally, as if the switch were on (#11390).
    @ObservationIgnored var tallyForTests: ((DevProbe.Link) -> Void)?
    /// Unit tests: no machines, agents or cards, whatever `init` restored. A simulator paired by an earlier run keeps
    /// its last snapshot, and a test of everything the model holds (the watch summary) would count those too (#1638).
    func forgetRestoredForTests() {
        machines = []
        sessionsByMachine = [:]
        interactionStore.interactions = [:]
        clearAllCells()
    }
    #endif
    /// The machine whose engine the pairing asks for (a newly paired group's hub machine).
    var pairingEngineMachine: MachineRef?
    /// After pairing, the first readiness answer decides whether to open the checklist. A relaunch goes to the app.
    var checklistPending: Bool {
        get { readiness.checklistPending }
        set { readiness.checklistPending = newValue }
    }

    /// The full-screen checklist is available only when the hub advertises readiness.
    var showsChecklist: Bool {
        hubFeatures.contains(AssistantReadiness.feature) && readiness.showsChecklist
    }
    /// A short message: the result of something just done, floating over the page for a moment (`ToastOverlay`; in the
    /// iPhone's shell in a window of its own, `ToastWindow`, docs/apple/shell.md「Connection status and toasts」).
    var toast: Toast? {
        didSet {
            if oldValue?.id != toast?.id { oldValue?.onDismiss?() }
        }
    }
    /// The extension page opened from a notification, widget or shortcut; not written to UserDefaults.
    var extensionOpen: ExtensionSystemOpen?
    /// What a chat's model last did on each Mac (`ComputerActivity`), kept by the open chat: the live screen shows it
    /// over the picture.
    var computerActivities: [MachineRef: ComputerActivity] = [:]
    /// What was open before a side session's open was redirected to its parent (`openChat`), for the parent's own set.
    @ObservationIgnored var switchingFrom: SessionKey??
    var openChat: SessionKey? {
        didSet {
            // A side session lives in its parent's chat (#7944): a notification, a Needs You card or a link that names one
            // opens the parent with it shown (ChatView takes `sideLanding`).
            var redirected = false
            if let k = openChat, !openingExactStar(k), let parent = sideFold.home[k] {
                sideLanding = SideLanding(parent: parent, side: sideFold.chat[k] ?? k)
                // the list re-setting the same side session (`redirectFoldedOpenChat`) counted its open already
                switchingFrom = .some(oldValue == k ? parent : oldValue)
                openChat = parent
                switchingFrom = nil
                redirected = true
            }
            if let oldValue, oldValue != openChat { releaseUnheldDetail(oldValue) }
            // a switch counted once: the parent's own set counts a side session's, against what was open before the
            // person's action (a side session of the chat already open is no switch, #40918)
            let before = switchingFrom ?? oldValue
            if !redirected, let k = openChat, k != before { SDKOperations.chatSwitchBegan(k, kind: "agent") }
            if openChat != nil { agentsNavigationRevision += 1 }
        }
    }
    /// The side session to show over its parent's chat once that chat is on screen (`openChat`); taken by the chat.
    var sideLanding: SideLanding?
    /// Cancels deferred list resets even after a newer targeted open has already been consumed.
    @ObservationIgnored var agentsNavigationRevision = 0
    /// An external link without a group can open the first hub before any hub has listed its sessions.
    @ObservationIgnored var provisionalChat: (key: SessionKey, latestAnswer: Bool, revision: Int)?
    /// An explicit Agents-tab selection returns to its list; targeted opens do not change this request.
    var agentsListReveal = 0
    /// Bumped each time the Inbox is entered at its root (the sidebar, a widget, a quick action, its tab on visionOS),
    /// also while its page stays up: the section bar opens on Needs You on every entry (#9053, `InboxPage`).
    var inboxEntries = 0

    /// User navigation, unlike `open` (notifications / links): choosing Agents discards its retained detail.
    func selectHomeTab(_ tab: AppTab) {
        if tab == .chats {
            openChat = nil
            openPersonalAgent = nil
            rememberAgentVisit(nil)
            agentsNavigationRevision += 1
            agentsListReveal = agentsNavigationRevision
        }
        if selectedTab != tab { selectedTab = tab }
    }
    /// A personal agent's conversation to open on the Agents page, over its list (a Spotlight result, #4519): ChatsView
    /// takes it as it takes `openChat`.
    var openPersonalAgent: PersonalAgentSession? {
        didSet { if openPersonalAgent != nil { agentsNavigationRevision += 1 } }
    }
    /// A chat to open at its latest answer, like a finished one from the list (ChatView takes it): a tap on a
    /// "Done" notification. From the background the session list is stale (the agent still reads as working until the
    /// hub's next list), so the chat cannot tell by itself that this turn finished unseen (2026-10-31).
    var latestAnswerFor: SessionKey?
    /// A hub link's message to land on once its chat shows (HubPageRouting, #2696); taken by that chat.
    var messageJump: MessageJump?
    /// A link resolves before its page subscribes. A newer row or removal invalidates
    /// that result without cancelling the user's request to open the exact key.
    @ObservationIgnored var resolvingLink: SessionKey?
    @ObservationIgnored var archivedLinkLookup: Task<Void, Never>? {
        didSet { if archivedLinkLookup == nil { resolvingLink = nil } }
    }

    func openingExactStar(_ key: SessionKey) -> Bool {
        #if os(iOS)
        messageJump?.key == key && messageJump?.starred != nil
        #else
        false
        #endif
    }
    /// An Inbox item a link asked to open (`HubPage.inboxItem`): the Inbox pushes it and clears this.
    var inboxToOpen: InboxOpenRequest?
    /// The Inbox's History tab asked for (`openInboxHistory`): the Inbox shows it and clears this.
    var inboxHistory: InboxHistoryRequest?

    /// The Inbox's History tab (#22964), at `focus`'s record when one is named: what Persona told you, which had a
    /// page of its own (Notifications) before. A link to that page, or `-openShellPage notifications`, lands here.
    func openInboxHistory(focus: String? = nil) {
        inboxHistory = InboxHistoryRequest(focus: focus)
        #if os(iOS)
        showShellPage(.inbox)
        #else
        selectedTab = .mail
        #endif
    }
    #if os(iOS)
    let pageVisibility = HubPageVisibility()
    @ObservationIgnored var deferredNavigationEntry: (page: HubPage, group: String)?
    #endif
    /// A to-do, knowledge entry or computer a link opened where no screen handles links itself (`HubLinkSheet`), over
    /// everything.
    var linkSheet: HubLinkSheet?
    /// A root `HubLinkSheet` queued while `shellSettings` is dismissing so UIKit doesn't drop the presentation (#14617).
    var pendingLinkSheet: HubLinkSheet?
    /// A pairing link from outside the app waiting for the user's Connect (`PairConfirmation`, #9929).
    var pairToConfirm: PairConfirmation?
    /// A refused send's Open Terminal (a dialog holds that session's terminal, #3752): its chat opens the terminal
    /// and takes it.
    var terminalAsk: SessionKey?
    /// The phone writes waiting for Allow / Deny, one shown at a time (#4456).
    @ObservationIgnored let phoneConfirmations = PhoneConfirmations()
    /// The one on screen (RootView's alert).
    var pendingConfirmation: PhoneConfirmation? { phoneConfirmations.current }
    /// Phone tool results the socket could not take yet, sent when it connects (#4456).
    @ObservationIgnored let toolResults = ToolResultOutbox()
    /// Remembered across launches together with the open dev chat (restoreChat), so a relaunch lands where you were.
    var selectedTab: AppTab = .assistant {
        didSet {
            if !usesPhoneChats {
                let next = selectedTab.rawValue
                if placeDefaults.string(forKey: "app.tab") != next {
                    placeDefaults.set(next, forKey: "app.tab")
                }
            }
            DevMode.shared.tab(selectedTab) // the screen in front, while Developing Persona records (#9460)
            #if DEBUG
            ShellTrace.shared.note("tab \(oldValue)->\(selectedTab)")
            #endif
            // The shell routes it now, not when a view is next drawn (docs/apple/shell.md).
            // Forward same-tab assignments while the router covers the tab with More or a pinned place (#39284).
            if selectedTab != oldValue || tabRouter?.isCoveringTab == true { tabRouter?.route(selectedTab, in: self) }
            // A to-dos push held while the Persona tab was not in front is read as it comes back.
            if selectedTab != oldValue { TodoStore.frontChanged() }
            #if os(visionOS)
            // The Inbox's own tab, which the TabView keeps up: picked, or routed to again while in front (a widget).
            if selectedTab == .mail { inboxEntries += 1 }
            #endif
            #if PERF_SIGNPOST
            PerfTrace.event("Tab selection", selectedTab.rawValue)
            #endif
        }
    }

    /// `selectedTab` without watching it, as `sessionsNow`: for values worked out where a view is built, not drawn
    /// (`ShellView`'s initial state is evaluated in `RootView`'s body, which then followed the tab and built the shell's
    /// tree again on every switch, #5438).
    var selectedTabNow: AppTab { _selectedTab }

    /// The iPhone's shell while it is on screen (`ShellState`): it takes every new tab as it is set.
    @ObservationIgnored weak var tabRouter: (any TabRouter)?

    /// An explicit tap in the trial opens the Agents list. It must not clear or replace the regular layout's
    /// last Agent. Targeted opens still go through openChat, independently of this launch preference.
    var agentVisit: String? { usesPhoneChats ? nil : Self.rememberedChat }

    func rememberAgentVisit(_ key: SessionKey?) {
        if !usesPhoneChats { Self.rememberChat(key) }
    }

    /// The dev chat that was open; saved when a chat opens, cleared when going back to the list.
    static func rememberChat(_ key: SessionKey?, defaults: UserDefaults = .standard) {
        let next = key?.path
        rememberedChat = next
        if let next {
            if defaults.string(forKey: "dev.openChat") != next {
                defaults.set(next, forKey: "dev.openChat")
            }
        } else if defaults.object(forKey: "dev.openChat") != nil {
            defaults.removeObject(forKey: "dev.openChat")
        }
    }
    /// The chat a rebuilt list opens again (ChatsView): what the launch had (`dev.openChat`), then what rememberChat
    /// says. Kept here, not read back from UserDefaults: a launch argument of that name cannot be removed, and the
    /// list came back to a chat just closed (#1868).
    static var rememberedChat: String? = savedPlace?.string(forKey: "dev.openChat").flatMap { $0.isEmpty ? nil : $0 }
    /// Where a launch reads the place the app was left (`app.tab`, `dev.openChat`, `assistant.current`). None in the app
    /// hosting unit tests: it starts as a new install does, whatever earlier runs left on the simulator, which changed
    /// the pages `MainPagesStackTests` measures (#9333). UI tests' target app is not such a host.
    static var savedPlace: UserDefaults? {
        #if DEBUG
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil { return nil }
        #endif
        return .standard
    }
    /// Incremented whenever `visibleSession` changes, so late conversation-scoped responses stay silent after A -> B -> A switches.
    @ObservationIgnored var visibleSessionGeneration: UInt64 = 0
    /// Session whose chat is on screen; its completion pings are suppressed.
    var visibleSession: SessionKey? {
        didSet {
            if heldInList != visibleSession { heldInList = nil; heldJustFinished = false }
            // the recently opened conversations: the home screen menu's (#2191)
            if visibleSession != oldValue {
                if let oldValue { releaseUnheldDetail(oldValue) }
                visibleSessionGeneration &+= 1
                RecentChatsStore.shared.shown(visibleSession)
            }
        }
    }
    /// The open agent that was Unread or Just finished: the Agents list keeps it in that section until
    /// its chat is left (`AgentListOrder.held`, #2213; user, 2026-11-05: it moves to Idle only after you leave).
    var heldInList: SessionKey?
    var heldJustFinished = false
    /// The rows the Agents list showed as Unread or Just finished during this visit and seen since (opened here, marked
    /// here, or seen elsewhere), by the section each was shown in (#12514). With `SeenRows.stay` each keeps its place
    /// there, drawn as Seen (`AgentListOrder.heldSeen`), until the list is refreshed (`releaseSeen`); Mark All as Seen
    /// lets its rows go at once. In memory only: a new launch starts without any.
    var seenThisVisit: [SessionKey: AgentListOrder.Held] = [:]
    /// The rows the list showed as Unread or Just finished during this visit that are still unseen, by that section
    /// (`noteShownUnseen`). Not watched: a row that finishes changes nothing the list derives until it is seen, when it
    /// moves into `seenThisVisit` (`markSeen`, `holdNotedSeen`).
    @ObservationIgnored var shownThisVisit: [SessionKey: AgentListOrder.Held] = [:]
    /// Mark All as Seen lets these rows go. The list can still show them unseen while the hub's replies arrive (#22027).
    @ObservationIgnored var batchSeenPending: Set<SessionKey> = []
    /// Tests: a choice of their own, whatever this device's setting.
    @ObservationIgnored var seenRowsForTests: SeenRows?
    @ObservationIgnored let seenRowsChoice = SeenRowsChoice()
    /// What a row read from Unread or Just finished does once seen, on this device (`SeenRows`).
    var seenRows: SeenRows { seenRowsForTests ?? seenRowsChoice.mode }
    /// The Agents list's notice opened Settings for that choice (#12514): its page brings the choice into sight once
    /// (`LayoutSettingsPage`).
    @ObservationIgnored var revealSeenRowsSetting = false
    var assistantConfig: APIClient.AssistantState? {
        didSet {
            if let g = hub?.group, let a = assistantConfig {
                if let m = assistantManagerID { assistantByManager[Self.managerKey(g, m)] = a } else { assistantByGroup[g] = a }
            }
            let nextHighlights = assistantConfig?.agentsHighlights == true
            if agentsHighlightsEnabled != nextHighlights {
                let was = agentsHighlightsEnabled
                agentsHighlightsEnabled = nextHighlights
                if was && !nextHighlights && assistantConfig != nil {
                    UserDefaults.standard.set(false, forKey: AgentHighlightsTab.storedSelectionKey)
                }
            }
            let nextDensity = VisualAnswersDensity.parse(assistantConfig?.visualAnswersDensity)
            if visualAnswersDensity != nextDensity { visualAnswersDensity = nextDensity }
            let nextIntelligentUI = assistantConfig?.intelligentUIV1 == true
            if intelligentUIV1Enabled != nextIntelligentUI { intelligentUIV1Enabled = nextIntelligentUI }
            DeviceFeatureChannel.record(assistantConfig?.featureDecisions)
            saveSnapshot()
            #if os(iOS)
            if oldValue?.main != assistantConfig?.main || oldValue?.leaders != assistantConfig?.leaders
                || oldValue?.pinnedConversations != assistantConfig?.pinnedConversations
                || oldValue?.conversationPinsOrthogonal != assistantConfig?.conversationPinsOrthogonal {
                HomeWidgetWriter.shared.schedule()
            }
            #endif
        }
    }
    /// Narrow switch read by `AgentsList` so unrelated `assistantConfig` refreshes do not redraw the Agents list (P5).
    var agentsHighlightsEnabled = false
    /// Narrow visual card density read by assistant cards (`auto` | `compact` | `text_only`, P5).
    var visualAnswersDensity: VisualAnswersDensity = .auto
    /// Narrow Phase 1 seamless HTML container Lab flag (`intelligent_ui_v1`, P5).
    var intelligentUIV1Enabled = false
    /// Confirmed by the current assistant; a cached snapshot does not start role requests.
    var collaborationRolesManager: String?
    var collaborationRolesEnabled: Bool { collaborationRolesManager != nil }
    /// Never derive this from the partial list or use the copy held in settings.
    var sidebarUnarchivedChatCount: Int? {
        hub?.sidebarTotals.count(manager: assistantManagerID, defaultID: managerRoster?.defaultID)
    }
    @ObservationIgnored var assistantSettingsReadSequence = 0
    @ObservationIgnored var collaborationRolesAppliedSequence = 0
    @ObservationIgnored var assistantRoleSnapshotSequence = 0
    @ObservationIgnored var assistantRoleSnapshotApplied = 0
    /// Per-manager pending optimistic state for ordinary conversation pins, direction-to-pin conversions (#31269),
    /// and unified pin ↔ sidebar tag group transitions (#45539).
    var conversationPinsPending = ConversationPinsPending()
    /// Per-manager pending optimistic state for sidebar conversation groups and per-chat tag overrides (#45539).
    var conversationGroupsPending = ConversationGroupsPending()
    @ObservationIgnored lazy var modelRoles = ModelRolesModel { [weak self] in
        guard let self, let manager = self.collaborationRolesManager else { return nil }
        return self.api?.manager(manager)
    }
    /// Bumped when `assistant_settings` arrives for the shown assistant so open settings pages (such as Labs) reload.
    var assistantSettingsRevision = 0
    /// Moves on each `assistant_watches` push from the hub-level group's hub (#21594), naming the assistant whose watches
    /// changed: an open Watching for You reads them again when they are the ones it shows.
    var assistantWatchesEvent = AssistantWatchesEvent()
    /// Bumped on hub changes relevant to `GET /api/v1/agents/highlights` while Highlights is enabled.
    var highlightsInvalidationRevision = 0
    /// GET /api/v1/assistant failed while no settings are held: the new-conversation page shows Couldn't Load Settings with a retry
    /// instead of a made-up launcher name (#4200). Held settings (or a restored snapshot) keep the page usable. An
    /// answer that names no launcher sets it too (current hubs always name one; purely defensive against old hubs).
    var assistantConfigLoadFailed = false
    /// Distinguishes visits to the same hub and assistant when an earlier request is still in flight.
    @ObservationIgnored var assistantPageGeneration = 0
    /// The conversation-backed directions the settings were read again for because the page's conversations did not
    /// list them (`refreshDirectionTree`): once each. One the hub never lists there (archived, on another computer, in
    /// another space) read them again on every tree push before.
    @ObservationIgnored var directionsReadFor: Set<String> = []
    /// The directions' names by leader conversation id (`GET /api/v1/assistant/leaders`): the sidebar's Directions group
    /// shows these instead of the conversations' titles. Read again with the assistant; empty without leaders.
    var directionNames: [String: String] = [:] {
        didSet {
            #if os(iOS)
            if oldValue != directionNames { HomeWidgetWriter.shared.schedule() }
            #endif
        }
    }
    /// Outside reporting directions by opaque direction id (#8236). The tree is authoritative when present; the flat
    /// leaders endpoint supplies names and navigation targets on older hubs without a tree. Runtime-only, and cleared
    /// with the assistant scope so one hub or manager's directions never appear on another's page.
    var outsideDirections: [String: DirectionTree.Direction] = [:]
    /// The flat endpoint's metadata-only copy, retained so a tree 404 can drop tree counts without dropping the rows.
    @ObservationIgnored var outsideDirectionFallback: [String: DirectionTree.Direction] = [:]
    /// The hub's direction tree (#4352, `GET /api/v1/assistant/directions/tree`): the directions' open to-dos with their
    /// state and Agents, for the sidebar's Pinned rows, the To-dos page and the Agents page. Read with the assistant, on
    /// every connect and on the `directions` event; nil from a hub without it (404) or before it is read.
    var directionTree: DirectionTree?
    @ObservationIgnored lazy var sidebarConversationTreePreference = StoredValue(
        wrappedValue: SidebarConversationTreePrefs.enabledByDefault, SidebarConversationTreePrefs.enabledKey,
        store: hubSelectionDefaults
    )
    var sidebarConversationTreeEnabled: Bool { sidebarConversationTreePreference.wrappedValue }
    var directionTreeReadConversationHomes = false
    /// The ordinary and Main Chat sidebar rows wait for an answer in the current mode. An opt-in answer may omit
    /// `conversations` when there are no ordinary homes. Pinned and other tree readers keep the last good answer.
    var sidebarConversationTree: DirectionTree? {
        directionTreeReadConversationHomes && sidebarConversationTreeEnabled ? directionTree : nil
    }
    /// Counts the current hub's hellos (its socket connecting again): a page that reads on reconnect follows it, so it
    /// reads on that alone and not on every push (#11516's page).
    var hubHellos = 0
    var healthIntakeRevision = 0
    /// Reads the matching catalog again when the default assistant's Dashboards places change.
    @ObservationIgnored var reloadExtensionPlaces: @MainActor (ExtensionSlots.Source) async -> Void = {
        await ExtensionSlots.shared.reload(for: $0)
    }
    /// A places read is under way, and another change came while it was: one more read follows it, never one per event.
    @ObservationIgnored var extensionPlacesReading = false
    @ObservationIgnored var pendingExtensionPlaces: ExtensionSlots.Source?
    /// Numbers the tree reads in the order they were asked; `directionTreeLanded` is the newest one whose answer was
    /// taken. An answer older than that is dropped; a read that fails moves neither, so it never makes an earlier
    /// good answer count as stale.
    @ObservationIgnored var directionTreeAsk = 0
    @ObservationIgnored var directionTreeLanded = 0
    @ObservationIgnored var assistantRetryInFlight: Task<Void, Never>?
    /// The assistant conversation shown in the Chat tab (persisted across launches).
    ///
    /// Stored before its observers are told (#2189). Observation tells them in `willSet`, while the old value is still
    /// there, and SwiftUI can draw right then: a tap's animated change first flushes what is pending, and the Persona
    /// page drawn in that flush read the old conversation, watched it again and never heard of the new one, so New Chat
    /// left the conversation on screen (and #1749's switch did not redraw the page). Stored first, a page drawn while
    /// observers are told reads the new value. Otherwise as `@Observable`'s own setter: an equal value tells no one.
    /// Dictate to Persona left this for the new assistant conversation's visible starter; it is never persisted.
    var dictationRequest: DictationRequest?
    #if os(iOS)
    /// One focus request for the visible new-chat composer, with identity across repeated widget taps.
    var starterComposerFocus: UUID?
    @ObservationIgnored var homeQuickActionTask: Task<Void, Never>?
    #endif
    /// The Persona page's one start at a time, typed or for a call (#31254 review B1, `AssistantStarts`).
    let assistantStarts = AssistantStarts()
    @ObservationIgnored var currentStore: SessionKey?
    var assistantCurrent: SessionKey? {
        get {
            access(keyPath: \.assistantCurrent)
            return currentStore
        }
        set {
            let old = currentStore
            currentStore = newValue
            if let old, newValue != old { releaseUnheldDetail(old) }
            if newValue != old, let k = newValue {
                SDKOperations.chatSwitchBegan(k, kind: "assistant")
                #if DEBUG
                if dictationRequest != nil { ShellTrace.shared.note("dictation request cleared by a conversation") }
                #endif
                dictationRequest = nil
                #if os(iOS)
                starterComposerFocus = nil
                #endif
            }
            if newValue != old { withMutation(keyPath: \.assistantCurrent) {} }
            #if os(iOS)
            if usesPhoneChats { phoneChats.selected(newValue, in: self) }
            #endif
            if !usesPhoneChats {
                let next = newValue?.path ?? ""
                if placeDefaults.string(forKey: "assistant.current") != next {
                    placeDefaults.set(next, forKey: "assistant.current")
                }
            }
            #if DEBUG
            if newValue != old {
                let name = { (k: SessionKey?) in k == nil ? "none" : k == self.assistantMain ? "main" : "other" }
                ShellTrace.shared.note("current \(name(old))->\(name(newValue))")
            }
            #endif
        }
    }
    /// Only the main assistant's new-conversation starter may take this exact request. Health leaves it for that page;
    /// an existing conversation cancels it, and taking it before starting dictation makes failure one-shot too.
    func takeDictationRequest(_ request: DictationRequest, uploadDest: String?) -> Bool {
        #if DEBUG
        ShellTrace.shared.note("dictation take match=\(dictationRequest == request) current=\(assistantCurrent != nil) health=\(uploadDest != nil)")
        #endif
        guard dictationRequest == request, uploadDest == nil else { return false }
        guard assistantCurrent == nil else {
            dictationRequest = nil
            return false
        }
        dictationRequest = nil
        return true
    }

    var debugShowNewChat = false
    /// Explicit New Chat navigation, including Dictate: older refreshes and first-message completions must not replace it.
    @ObservationIgnored var assistantNewChat = 0
    func noteNewAssistantChat() { assistantNewChat += 1 }
    /// An async hub/manager refresh's fallback, only if no newer New Chat happened while it was away.
    func selectAssistantMain(after generation: Int) {
        guard generation == assistantNewChat, assistantCurrent == nil else { return }
        #if os(iOS)
        if usesPhoneChats, phoneChats.choice != .main || assistantMain == nil { return }
        #endif
        assistantCurrent = assistantMain
    }
    /// Bumped whenever another page hands the user to a Persona conversation (`askPersona`): the Persona tab goes back
    /// to its conversation even when it is the one already shown (a pushed Knowledge page would otherwise stay on top).
    var assistantReveal = 0
    /// Bumped when the current assistant really changes (a pick in the switcher, its manager leaving the roster): the
    /// Persona page's pushed pages (the profile, scheduled tasks, memory…) read the one before and write to the next, so
    /// they close (`AssistantView`). A re-read of the same assistant (back online, the default moving under a pick) isn't one.
    var assistantSwitches = 0
    /// The manager of a conversation opened as another assistant's while the app hasn't listed it yet
    /// (`openAssistantConversation(_:manager:)`): its links are read through it, its offline note shows and the top bar
    /// names it. It doesn't switch the current assistant.
    var assistantItemManagers: [SessionKey: String] = [:]
    /// Compact context asked here, and when: the chat says Compacting until the hub's word on it arrives (#1762).
    var compactionRequests: [SessionKey: Date] = [:]
    /// The failed compaction the user closed, per conversation (`MainConversationActions.key`).
    var compactionDismissed: [SessionKey: String] = [:]
    /// What the composer's note shows for a conversation's compaction (`CompactionTracker` works it out).
    var compactionShown: [SessionKey: MainConversationActions.Shown] = [:]
    /// New Main Chat… was picked (the top bar's menu, the sidebar's): the Persona page asks before doing it.
    var newMainAsked = false
    /// Clear context on this device (#5100): set before the request, so the page stays the empty conversation.
    var mainClear = MainClearState()

    @ObservationIgnored var chats: [SessionKey: ChatStore] = [:]
    /// Coordinates non-reentrant per-group flushes and coalesced retry timers for `Outbox.swift`.
    @ObservationIgnored let outboxFlushGate = OutboxQueueEngine.FlushGate<String>()
    /// The groups whose outbox is going out now (`flushOutbox`): one group sending does not hold back another.
    var flushingOutbox: Set<String> { outboxFlushGate.active }
    /// Kept messages (#10194) a Retry or Delete is on its way for: a second tap does nothing.
    @ObservationIgnored var undeliveredActions: [SessionKey: Set<String>] = [:]
    /// Conversations whose owner explicitly triggered "Stop background tasks and send" and the request is in flight (#25101).
    var stoppingBackgroundUndelivered: Set<SessionKey> = []
    /// Latest plain-language refusal from "Stop background tasks and send", keyed by conversation (#25101).
    var stopBackgroundUndeliveredErrors: [SessionKey: String] = [:]
    /// Stopped Agents currently resuming in the background before delivering a chat message (#40706).
    var resumingStoppedAgents: Set<SessionKey> = []
    /// Latest auto-resume error per stopped Agent, cleared on retry or once the session becomes writable (#40706).
    var stoppedAgentResumeErrors: [SessionKey: String] = [:]
    var heldActionRequests: Set<HeldActionTarget> = []
    /// The startup read and the changes to replay over it; nil once the persisted receipts have been published.
    @ObservationIgnored var heldRetryRestoration: HeldRetryRestoration?
    var heldRetryReceipts: Set<HeldRetryOffer> = [] {
        didSet {
            guard heldRetryReceipts != oldValue else { return }
            if let restoration = heldRetryRestoration {
                if restoration.recordsChanges {
                    let old = oldValue, new = heldRetryReceipts
                    restoration.changes.append { $0.subtracting(old).union(new) }
                }
            } else {
                HeldRetryOffer.save(heldRetryReceipts, in: stateFolder)
            }
        }
    }
    /// Per group: the one retry of its waiting messages due in a few seconds (`retryOutboxSoon`).
    var outboxRetry: [String: Task<Void, Never>] { outboxFlushGate.retryTasks }
    /// Messages whose bubble a line of the chat with their words, and no `client_msg_id`, took while their request was still
    /// out. It may be their copy, or the same words from a little earlier that the app had not read yet: how the send ends
    /// says which (`settleEchoed`). Not drawn; in the outbox like the others.
    @ObservationIgnored var echoed: [SessionKey: [PendingMessage]] = [:]
    /// Messages the hub took to send by itself later (`keptUndelivered`), for whoever still follows one by its id.
    @ObservationIgnored var keptSends: Set<UUID> = []
    /// One selective shell-question resend per conversation; ordinary outbox flushing remains independent.
    @ObservationIgnored var resendingShellStarts = Set<SessionKey>()
    #if DEBUG
    @ObservationIgnored var inboxHandOffDoneForTests: ((PendingMessage.InboxHandOff) -> Void)?
    #endif
    /// A background wake can connect a socket without starting foreground route rechecks.
    @ObservationIgnored var routesInForeground = false
    /// When `suspendLinks()` ran and what network path generation was active, so short same-path foreground
    /// switches preserve `routeBackoff` instead of re-probing unreachable LAN candidates immediately.
    @ObservationIgnored var linksSuspendedAt: ContinuousClock.Instant?
    @ObservationIgnored var linksSuspendedPathGeneration: Int?
    /// Active background wake leases (silent push, HealthKit workout wake); suspending links while
    /// another lease is held would cut short an in-flight background tool call.
    @ObservationIgnored var backgroundWakeLeases: Set<UUID> = []
    @ObservationIgnored let outboxWriter = OutboxQueueEngine.DebouncedWriter(delay: .milliseconds(300))
    /// This device's own recent sends, and the withdrawn ones already handled (#24231, WithdrawnMessages.swift).
    @ObservationIgnored var ownSends = OwnSends()
    @ObservationIgnored let ownSendsWriter = Debouncer(.milliseconds(300))
    /// The saved record's read at launch (`restoreOwnSends`): a withdrawal waits for it.
    @ObservationIgnored var ownSendsLoad: Task<Void, Never>?
    /// Withdrawals are handled one after another, each after the one before (`messagesWithdrawn`).
    @ObservationIgnored var withdrawals: Task<Void, Never>?
    /// By group and machine.
    @ObservationIgnored var launcherCache: [MachineRef: [Launcher]] = [:]
    /// What each machine's launcher pickers run with none picked (`LauncherDefault`), loaded with `launcherCache`.
    @ObservationIgnored var launcherDefaults: [MachineRef: LauncherDefault] = [:]
    /// What each machine's New Agent list says is left out there, with why (`unavailable`, #8109: the Persona-managed
    /// providers whose own-service rule skips it), loaded with `launcherCache`; empty from an older hub.
    @ObservationIgnored var launcherUnavailable: [MachineRef: [UnavailableLauncher]] = [:]
    /// The active model profile's Agent presets offered on each machine, loaded with `launcherCache`.
    @ObservationIgnored var launcherTiers: [MachineRef: [AgentPreset]] = [:]
    @ObservationIgnored var launcherTierProfile: [MachineRef: AgentPresetProfile] = [:]
    /// The main chat's own picker (`?purpose=assistant`, #5033): its eligible launchers, the effective Main chat
    /// default, and what can't run there with why. Separate from `launcherCache`, which serves the agent.new purpose.
    nonisolated struct AssistantLauncherScope: Hashable {
        var machine: MachineRef
        var manager: String?
        var main: Bool = false
        var purpose: String = "assistant"
    }
    /// Only the assistant settings that decide whose launcher catalog and effective default the picker shows. Volatile
    /// conversation and preference fields are deliberately not part of this signature.
    nonisolated struct AssistantLauncherSignature: Equatable, Sendable {
        var group: String
        var requestedManager: String?
        var respondingManager: String?
        var machineID: String
        var launcher: String
    }
    nonisolated static let assistantLauncherRecheckInterval: TimeInterval = 10 * 60
    @ObservationIgnored var lastAssistantLauncherSignature: AssistantLauncherSignature?
    @ObservationIgnored var lastAssistantLauncherInvalidation: Date?
    @ObservationIgnored var assistantLauncherCache: [AssistantLauncherScope: APIClient.LaunchersResponse] = [:] {
        didSet { if assistantLauncherCache.isEmpty { assistantLauncherCachedAt = [:] } }
    }
    /// When each answer in `assistantLauncherCache` came, for a caller that passes `assistantLaunchers(maxAge:)`.
    @ObservationIgnored var assistantLauncherCachedAt: [AssistantLauncherScope: Date] = [:]
    /// The age past which the new conversation's model menu reads its launcher list again: the hub's own list cache lasts
    /// as long, and a list read while a computer was slow can leave out a runtime it runs.
    nonisolated static let assistantLaunchersFresh: TimeInterval = 60
    /// The clock `assistantLauncherCachedAt` is read against (tests move it).
    @ObservationIgnored var assistantLauncherClock: () -> Date = Date.init
    @ObservationIgnored var assistantLauncherReads: [AssistantLauncherScope: Int] = [:]
    @ObservationIgnored var assistantLauncherReadID = 0
    @ObservationIgnored let assistantStarterCache = AssistantStarterCache()
    /// Observed because the cache above is intentionally not observed: a fresh answer must redraw the composer's title.
    var assistantLauncherRevision = 0
    /// Only a settings snapshot should start another picker request. Kept separate from the answer revision so a
    /// completed request never re-triggers itself, and from the global launcher revision used by New Chat/providers.
    var assistantLauncherRequestRevision = 0

    /// The hub-level group's client: for pages about the hub (Persona, Inbox, its settings). A session's, a machine's
    /// or an interaction's requests go to its own group (`api(_:)`). The assistant's routes go to the manager the Persona
    /// page shows (`APIClient.showing`).
    var api: APIClient? { hub.map { $0.api.showing(assistantPick(in: $0.group)) } }
    var isPaired: Bool { !links.isEmpty }
    /// Demo Mode: the made-up hub inside the app (DemoHub), no server at all. Remembered across launches until the
    /// user leaves it or pairs. It is a group of its own, the only one.
    var isDemo: Bool { links.first?.isDemo == true }
    static let demoKey = "demo.on"

    /// `personas`: a store of its own (tests: a folder and defaults of their own); the app's otherwise.
    init(stateFolder: URL? = nil, personas store: PersonaStore? = nil,
         readHubRegistry: @escaping () -> HubStore.Loaded = { HubStore.read() }, hubSelectionDefaults: UserDefaults = .standard,
         homeDefaults: UserDefaults? = AppModel.savedPlace,
         deferBootDraftsLoad: Bool = false) {
        let launchInitStart = stateFolder == nil ? Date() : nil
        defer {
            if let launchInitStart { SDKTelemetry.noteAppModelInit(start: launchInitStart, end: Date()) }
        }
        self.stateFolder = stateFolder
        // Composer saved state (drafts, quotes, comments): read once per launch (never twice via stored property
        // initializers). Tests with an isolated `stateFolder` (#24231) load synchronously once unless exercising
        // `deferBootDraftsLoad`; production app boot loads once off the main thread via `CacheWrites` and merges
        // without overwriting any draft typed early.
        if stateFolder != nil, !deferBootDraftsLoad {
            let saved = (Self.savedDrafts(in: stateFolder), Self.savedContexts(in: stateFolder), Self.savedComments(in: stateFolder))
            draftStorage = saved.0
            composerContexts = saved.1
            composerComments = saved.2
            draftMarks = Self.marks(saved.0, saved.1, saved.2)
            bootDraftsLoaded = true
        }
        navigationCounts = NavigationCounts(folder: stateFolder)
        self.readHubRegistry = readHubRegistry
        self.hubSelectionDefaults = hubSelectionDefaults
        placeDefaults = homeDefaults ?? .standard
        #if os(iOS)
        phoneChats = PhoneChatResume(defaults: placeDefaults,
                                     phone: homeDefaults != nil && UIDevice.current.userInterfaceIdiom == .phone)
        #endif
        personas = store ?? PersonaStore()
        appearance = AppearanceStore(
            style: AppStyle.current,
            onStyleChange: { AppStyle.current = $0 }
        )
        RetiredPreferences.clear(from: .standard)
        Task.detached(priority: .utility) { LarkAttachment.staging.sweep() }
        connection = ConnectionStatus()
        assistantPicks = AssistantPickStore.load(folder: stateFolder)
        DemoHub.install()
        #if DEBUG
        // `-openWelcome YES`: start unpaired and out of Demo Mode, on the pairing page (DemoModeTests); with `-demo.on YES`
        // too, Demo Mode from a clean start (UI tests, `launchPersona`).
        if UserDefaults.standard.bool(forKey: "openWelcome") {
            HubStore.save(HubRegistry()) // known empty: deletes the registry and the old single pairing
            StateCache.remove(Self.snapshotName(""), in: stateFolder) // and the lists it left: Demo Mode would show them (a paired app)
            UserDefaults.standard.removeObject(forKey: Self.demoKey)
        }
        #endif
        switch readHubRegistry() {
        case .registry(let r): registry = r
        case .unreadable:
            // Not "unpaired": launched before the first unlock after boot (a push in the background). Nothing is
            // saved until it reads (`saveRegistry`); it is read again when the app comes to the front.
            registry = HubRegistry()
            registryUnreadable = true
        }
        #if DEBUG && os(visionOS)
        // `-openWelcome YES` just emptied the registry: known empty, even when the keychain cannot be read at all (an
        // unsigned simulator build has no keychain entitlement, errSecMissingEntitlement), so `-demo.on YES` starts Demo Mode.
        if UserDefaults.standard.bool(forKey: "openWelcome"), registryUnreadable {
            registry = HubRegistry()
            registryUnreadable = false
        }
        #endif
        hubGroup = hubSelectionDefaults.string(forKey: Self.hubGroupKey) ?? ""
        if !usesPhoneChats, let raw = homeDefaults?.string(forKey: "app.tab"), let tab = AppTab(rawValue: raw) {
            selectedTab = tab
        }
        // Remembered as `SessionKey.path`: no group in it is the default group.
        if selectedTab == .chats, let v = homeDefaults?.string(forKey: "dev.openChat") {
            openChat = SessionKey(path: v)
        }
        if !usesPhoneChats, let v = homeDefaults?.string(forKey: "assistant.current") {
            assistantCurrent = SessionKey(path: v)
        }
        connection.lives = { [weak self] in self?.links.map(\.live) ?? [] }
        connection.onPathChange = { [weak self] in self?.recheckRoutes() }
        interactionStore.sessionExists = { [weak self] key in self?.sessionRegistry.index[key] != nil }
        interactionStore.onInteractionsChanged = { [weak self] settled, added in
            guard let self else { return }
            self.saveSnapshot()
            self.countBadges()
            self.withdrawSettled(settled)
            PermissionDiff.prewarm(added)
            self.lookUpCardSessions()
        }
        #if DEBUG
        connection.traceShown = { [weak self] phase in self?.traceLink(nil, line: "link shown \(phase)") }
        #endif
        buildLinks()
        if registry.hubs.isEmpty, !registryUnreadable, UserDefaults.standard.bool(forKey: Self.demoKey) {
            links = [makeLink("", .demo)]
        }
        if isPaired { restoreSaved() }
        if stateFolder == nil { loadComposerDraftsAsync() }
        WatchSync.shared.configProvider = { [weak self] in self.flatMap { $0.watchConfigs().configs[""] ?? $0.watchConfigs().configs.values.first } }
        WatchSync.shared.configsProvider = { [weak self] in
            guard let self, !self.isDemo, !self.registry.hubs.isEmpty else { return nil }
            let all = self.watchConfigs()
            // The watch asked and a group has no credential for it (the hub was not reachable then): try again now,
            // the result goes to the watch when it is there.
            if all.missing?.isEmpty == false { Task { await self.upgradeCredentials() } }
            return all
        }

        // Settings › Appearance › Language (docs/apple/ios.md「Interface language」): written for the next launch, the extensions and the watch.
        let language = LanguageStore.shared.apply()
        WatchSync.shared.onActivated = { [weak self] in
            WatchSync.shared.push(language: language)
            // All-day recording: the erases and deletes the watch hasn't confirmed go now that a send reaches it
            // (docs/assistant/day-recap.md「Erasing」「Deleting」), paired with a hub or not.
            RecordingDayReceiver.shared.sessionActivated()
            guard let self, self.isPaired, !self.isDemo else { return }
            RecordingModule.tellWatch(awaitingHello: self.hub?.isAwaitingHello ?? true) // never push "off" before live hello (#41329)
            WatchSync.shared.push(persona: self.personas.chosenID)
            self.pushWatchConfigs()
            summariesChanged()
        }
        personas.onChange = { [weak self] in
            self?.applyPersonaPalette()
            self?.followAppIcon()
            #if os(iOS)
            HomeWidgetWriter.shared.schedule()
            #endif
        }
        appearance.onColorSchemeDidChange = { [weak self] in
            self?.followAppIcon() // Paper on the home screen takes the same look
        }
        applyPersonaPalette()
        connection.onCaughtUp = { [weak self] in
            self?.flushOutbox()
            self?.askAboutFailed()
        }
        let leaving = [UIApplication.didEnterBackgroundNotification, UIApplication.willTerminateNotification]
        for name in leaving {
            NotificationCenter.default.addObserver(forName: name, object: nil, queue: .main) { @Sendable [weak self] _ in
                MainActor.assumeIsolated {
                    guard let self else { return }
                    #if DEBUG || PERF_SIGNPOST
                    let boundary: StaticString = name == UIApplication.didEnterBackgroundNotification ? "Background flush" : "Termination flush"
                    let flush = ChatBaseline.begin(boundary)
                    #endif
                    self.outboxWriter.flush() // a message deleted just now would come back at the next launch
                    self.flushSnapshot()
                    self.flushDraftCaches()
                    self.flushChatCaches()
                    ChatTrace.shared.flush()
                    if self.stateFolder == nil { TodoStore.flushSharedCache() }
                    if name == UIApplication.didEnterBackgroundNotification {
                        AppDelegate.inBackground("disk-caches", done: {}) {
                            #if DEBUG || PERF_SIGNPOST
                            let drain = ChatBaseline.begin("Cache drain")
                            defer { ChatBaseline.end("Cache drain", drain) }
                            #endif
                            await CacheWrites.drain()
                        }
                    }
                    #if os(iOS)
                    HomeWidgetWriter.shared.flush() // the widgets keep what the app last showed
                    #endif
                    #if DEBUG || PERF_SIGNPOST
                    ChatBaseline.end(boundary, flush)
                    #endif
                }
            }
        }
        NotificationCenter.default.addObserver(forName: UIApplication.didReceiveMemoryWarningNotification, object: nil, queue: .main) { @Sendable [weak self] _ in
            ChatPrewarmCache.shared.clear()
            MainActor.assumeIsolated { self?.pruneInactiveCells() }
        }
        #if os(iOS)
        HomeWidgetWriter.shared.source = { [weak self] in self?.homeSnapshotSource() }
        #endif
        // A tool call or async HealthKit recovery answered a source's permission (#7659, #18548): a refused or
        // recovered source updates the hub's tool list on both iOS and visionOS.
        NotificationCenter.default.addObserver(forName: .phoneAccessAnswered, object: nil, queue: .main) { @Sendable [weak self] _ in
            MainActor.assumeIsolated { self?.registerPhone() }
        }
        if registryUnreadable {
            NotificationCenter.default.addObserver(forName: UIApplication.protectedDataDidBecomeAvailableNotification, object: nil,
                                                   queue: .main) { @Sendable _ in MainActor.assumeIsolated { AppModel.shared.retryRegistry() } }
        }
        DemoHub.shared.onNotSent = { [weak self] in self?.toast = Toast(DemoText.notSent) }
        ChatTimelineU7Store.shared.registerProtectionSource(self) { [weak self] in
            self?.activeTimelineConversations() ?? []
        }
        countBadges()
        startHeldRetryRestoration()
        #if os(iOS)
        keptTodos.warm()
        #endif
    }

    /// Feishu conversations changed (the old API's `lark` event, or the messaging source's): the chats and lists
    /// waiting for them read again; a change of the display settings is read too.
    func larkChanged(_ feedIDs: [String], settingsChanged: Bool, account: Int?, source: String? = nil, isHub: Bool, group: String) {
        let hubLink = link(group)
        if isHub {
            let primarySource = hubLink?.api.messagingSource
            LarkSync.shared.received(feedIDs, account: account, source: source,
                                     includeUnscoped: source != nil && source == primarySource)
        }
        guard settingsChanged || feedIDs.isEmpty, let hubLink else { return }
        // Message display settings are the hub's own account's (LarkMessageDisplay). A messaging source applies each
        let messaging = hubLink.api.messagingSource != nil
        guard account == nil || messaging else { return }
        Task {
            if account == nil { await hubLink.larkDisplay.refresh(using: hubLink.api) }
            guard messaging else { return }
            if settingsChanged { LarkSync.shared.displayChanged() } else { LarkSync.shared.everything() }
        }
    }


    // MARK: Derived

    /// A session this app just started, until the hub's next list for its machine (which replaces it) has it: its
    /// chat opened with no title (「对话 · 对话」) and no machine until then.
    func adopt(_ s: Session) {
        guard session(s.key) == nil, keepingUndeletedConversations([s]).first != nil else { return }
        sessionsByMachine[s.machineRef, default: []].append(s)
    }

    /// A Persona conversation this app just started with `text` as its first message: listed at once (`adopt`) and
    /// opened on that message as sent (`showSent`), not on No messages yet until claude has written it (#511, #527). Every
    /// place that starts one goes through here.
    func began(_ s: Session, text: String, images: [ImagePayload] = []) {
        adopt(s)
        // Matched to the transcript's copy by its words: not for a message of images only.
        if !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { showSent(s.key, text: text, images: images) }
    }

    func machine(_ ref: MachineRef) -> Machine? { machines.first { $0.id == ref.id && $0.group == ref.group } }
    /// A machine for a view that shows only what it is called and where (title, name, icon, home): drawn again when a
    /// machine is added, removed or renamed (`machineChoices`), not on every heartbeat (`last_seen`, the stats), which
    /// `machine(_:)` follows. The open chat read that, and every machine's heartbeat drew it again, every row with it
    /// (#1337). Its live fields (online, last seen) may be stale.
    func namedMachine(_ ref: MachineRef) -> Machine? {
        _ = machineChoices
        return machinesNow.first { $0.id == ref.id && $0.group == ref.group }
    }
    /// The machines, as `namedMachine(_:)`.
    var namedMachines: [Machine] {
        _ = machineChoices
        return machinesNow
    }
    /// A machine of the hub-level group (the assistant's, a hub setting's).
    func hubRef(_ id: String) -> MachineRef { MachineRef(group: hub?.group ?? "", id: id) }
    /// The hub-level group's machines (pages about the hub: Persona, its settings).
    var hubMachines: [Machine] { let g = hub?.group ?? ""; return machines.filter { $0.group == g } }
    /// The machine the hub runs on (it reports itself as "local"): where the assistant lives by default.
    var hubMachineID: String { hubMachines.first { $0.kind == "local" }?.id ?? hubMachines.first?.id ?? "" }

    /// The hub-level group's Persona conversations (each hub has its own Persona), newest first, with any in-flight

    /// Folded children of an open session. One cell per parent, filled when the lists land: a view reads that cell,
    /// not every agent (`sessionsNow` and `childIndex.knownNow` are not watched).
    func childRows(_ parent: SessionKey) -> [Session] {
        sessionRegistry.childRows(parent, compute: { self.foldedChildren(parent) }, protected: protectedSessionKeys)
    }

    /// Every row folded under `parent` that this app holds, its side sessions too: what is still missing is read by it.
    func everyFoldedChild(_ parent: SessionKey) -> [Session] {
        ChildSessions.children(of: parent, in: sessionsNow + childIndex.knownNow(parent))
    }

    func foldedChildren(_ parent: SessionKey) -> [Session] {
        let rows = everyFoldedChild(parent)
        // A side session is no child card in its parent's chat: its chip and sheet have it (#7944, `SideFold`).
        guard sideFoldGroups.contains(parent.group) else { return rows }
        return rows.filter { !SideFold.isSideRow($0) }
    }

    func refreshChildFold(_ parent: SessionKey) {
        sessionRegistry.refreshChildFold(parent) { self.foldedChildren(parent) }
    }


    /// Chats kept in memory besides the ones on screen or subscribed: every session ever opened used to stay, all
    /// its loaded history with it. A dropped one comes back from the disk cache and the hub.
    static let keptChats = 8
    @ObservationIgnored var chatUse: [SessionKey: Int] = [:]
    @ObservationIgnored var chatTick = 0


    func evictChats() {
        // A chat with messages still going out stays (its pending list is the outbox).
        let idle = chats.keys.filter { k in
            subscribers[k] == nil && !shown.contains { $0.key == k } && k != visibleSession && chats[k]?.pending.isEmpty != false
        }
        guard idle.count > Self.keptChats else { return }
        for k in idle.sorted(by: { chatUse[$0, default: 0] < chatUse[$1, default: 0] }).prefix(idle.count - Self.keptChats) {
            chats[k]?.flushCache()
            chats[k]?.stopCaching()
            #if DEBUG && os(iOS)
            if let store = chats[k] { ProductionContinuityShadow.shared.close(store) }
            #endif
            #if DEBUG
            ChatTrace.shared.note(k, "store evicted from memory")
            #endif
            chats[k] = nil
            chatUse[k] = nil
            resetTimelineIfUnused(k)
        }
        ChatTimelineU7Store.shared.trimRetained(
            keeping: Self.keptChats, protecting: activeTimelineConversations()
        )
    }

    // MARK: Subscriptions

    /// Who keeps each chat subscribed (one id per chat view): two views of the same session — opened again from its
    /// space page, or from a notification — must not end each other's subscription when one goes away.
    @ObservationIgnored var subscribers: [SessionKey: Set<UUID>] = [:]
    /// Chat views on screen, newest last: `visibleSession` is the top one.
    @ObservationIgnored var shown: [(owner: UUID, key: SessionKey)] = []
    @ObservationIgnored var filling = Set<SessionKey>()
    /// A new subscription owns a new gate. A newer list landing invalidates only
    /// the outstanding answer, leaving the next queued hint with its owner.
    final class DetailRead {
        var gate = FetchHint()
        var listGeneration = 0
    }
    @ObservationIgnored var detailReads: [SessionKey: DetailRead] = [:]

    func endDetailSubscription(_ key: SessionKey) {
        if resolvingLink == key { resolvingLink = nil }
        detailReads[key] = nil
        detailAt[key] = nil
    }

    /// A merged page can carry unchanged rows from other managers. Only a
    /// change to this exact key supersedes its outstanding detail request.
    func invalidateDetails(on ref: MachineRef, from previous: [Session], to rows: [Session]) {
        if let key = resolvingLink, key.machineRef == ref, rows.contains(where: { $0.key == key }) {
            resolvingLink = nil
        }
        for (key, read) in detailReads where key.machineRef == ref {
            if previous.first(where: { $0.key == key }) != rows.first(where: { $0.key == key }) {
                read.listGeneration &+= 1
                detailAt[key] = nil
            }
        }
    }
    /// The revision each held chat's last exact row answer stands at (`sessions_lookup`): a hint that starts there and
    /// does not name the chat leaves that row as it was (#9479).
    @ObservationIgnored var detailAt: [SessionKey: String] = [:]
    @ObservationIgnored var childHints: [SessionKey: FetchHint] = [:]
    /// Parents with a forced Overview child refresh queued behind an in-flight `childHints` read.
    @ObservationIgnored var childForceQueued: Set<SessionKey> = []
    /// Active model-owned per-parent child refresh runner tasks (never cancelled by a sheet `.task` closing).
    @ObservationIgnored var childRefreshTasks: [SessionKey: Task<Void, Never>] = [:]
    /// Latest `APIClient` supplied for each active per-parent child refresh loop.
    @ObservationIgnored var childRefreshAPIs: [SessionKey: APIClient] = [:]
    /// Per-caller cancellable waiters for the active per-parent `childHints` refresh loop, keyed by waiter token.
    @ObservationIgnored var childRefreshWaiters: [SessionKey: [UUID: CheckedContinuation<Void, Never>]] = [:]
    /// Folded children of open chats, kept out of the root list window.
    let childIndex = ChildSessionIndex()
    /// The child card to open after a link to that child landed on its parent. A new token each time, so a second
    /// link to the same child opens the card again. Nil for an ordinary open.
    var revealChild: ChildReveal?
    @ObservationIgnored var revealToken = 0
    /// Open / subscribed chats whose exact row the hub answered with none (#8748): the composer says why instead of
    /// sitting disabled with no explanation. Cleared when a row lands or the chat is no longer held.
    var missingSessionDetails: Set<SessionKey> = []
    /// Rows `retainHeldSessionRows` kept across a filtered complete landing (#8748). Not observed: only the refresh
    /// gate reads it. Cleared when the chat is no longer held, or a landing includes that row again.
    @ObservationIgnored var retainedSessionKeys: Set<SessionKey> = []


    // MARK: Terminal streams

    /// What a group's hub listed in its hello (`terminal_stream`: the terminal tab can subscribe to live frames).
    func features(_ group: String) -> Set<String> { link(group)?.features ?? [] }
    /// What the hub-level group's hub listed (hub-level pages: connectors, skills…).
    var hubFeatures: Set<String> { hub?.features ?? [] }
    var loadsHealth: Bool { hub?.loadsHealth == true }
    /// The pictures a message may carry on `group`'s hub (nil: the hub-level one) to a session of `agent`: its hello's
    /// `image_limits` (#12973), the standard ones from a hub before them.
    func imageLimits(_ group: String? = nil, agent: String? = nil) -> ImageLimits {
        (group.flatMap { link($0) } ?? hub)?.hello.imageLimits?.limits(for: agent) ?? .standard
    }
    /// The pictures a message to `key` may carry (`imageLimits`, by its hub and its agent).
    func imageLimits(_ key: SessionKey) -> ImageLimits { imageLimits(key.group, agent: session(key)?.agent) }
    /// The hub-level group's hub's desktops: Mac apps connected and computers where Persona Link reports you at them
    /// (`DesktopDevice`, the banner in DesktopPresence.swift).
    var desktops: [DesktopDevice] { hub?.desktops ?? [] }
    /// What the hub-level group's hub said it is in its hello: build and protocol, for the compatibility notices
    /// (docs/operations/hub-update.md「Compatibility」); nil until it said anything.
    var hubHello: HubHello? {
        guard let hello = hub?.hello, hello != HubHello() else { return nil }
        return hello
    }
    /// Moves on each `managers` push from the hub-level group's hub: its roster changed (docs/assistant/managers.md).
    var managersRevision = 0
    /// Each group's hub's managers, as `AppModel+Managers.swift` reads them; a group without one: a hub from before
    /// managers, or not read yet.
    var managerRosters: [String: ManagerRoster] = [:] {
        didSet {
            for link in links {
                if let id = managerRosters[link.group]?.defaultID, id != oldValue[link.group]?.defaultID {
                    link.sidebarTotals.identifyDefault(id)
                }
            }
            if managerRosters != oldValue {
                let waiting = legacyWaitingAgentsByGroup()
                if waiting != assistantWaitingByGroup { assistantWaitingByGroup = waiting }
                // Persist the roster at once, independent of the throttled snapshot (#42652): a process killed within
                // seconds of the first connection still resolves the assistant offline. The comparison above skips an
                // identical dictionary, so a repeated read or push does not rewrite the file.
                ManagerRosterStore.save(managerRosters, folder: stateFolder)
                #if DEBUG
                rosterPersistWritesForTests += 1
                #endif
            }
            refreshHealthRelays()
        }
    }
    #if DEBUG
    /// How many times the roster store was actually written in this model (a repeated identical roster does not count).
    var rosterPersistWritesForTests = 0
    #endif
    /// Each group's latest roster read: an earlier one answering after it is dropped.
    @ObservationIgnored var managerRosterReads: [String: Int] = [:]
    /// The groups whose roster in `managerRosters` is the one the last launch kept (`restoreSnapshot`), until the hub
    /// answers its own (`refreshManagerRoster`). The pages show by a kept one from the start, but no request is named
    /// or filtered by it (`rosterAsked`): the hub may have one manager by now.
    var rostersKept: Set<String> = []
    /// The groups whose hub answered that it has no roster (a hub from before managers): a pick kept from another time
    /// names nothing there, and nothing is filtered (`assistantScope`).
    var managerRosterUnsupported = Set<String>()
    /// Each group's managers' inbox counts as its roster last told them (`HubManager.inboxNeedsYou`), by manager id; one
    /// the hub told none for is not in it. Apart from `managerRosters`, which every page that names a manager reads: these
    /// move with every change of an inbox, and only the switcher shows them.
    var inboxNeedsYou: [String: [String: Int]] = [:]
    /// The agents waiting for the user at each assistant of each hub group, by group then manager id
    /// (`AssistantBadges.waiting`): counted with the tab badges, set only when a number changes.
    var assistantWaitingByGroup: [String: [String: Int]] = [:]
    /// The agents waiting for the user at each assistant of the hub-level group's hub, by manager id.
    var assistantWaiting: [String: Int] {
        guard let group = hub?.group else { return [:] }
        return assistantWaitingByGroup[group] ?? [:]
    }
    /// The hub-level hub's sessions in Needs You, every assistant's, as last read from a hub with bounded lists
    /// (`readNeedsYou`); nil until read, or where the app's own lists are whole.
    @ObservationIgnored var needsYou: (group: String, rows: [Session])?
    @ObservationIgnored var needsYouRead: Task<Void, Never>?
    @ObservationIgnored var needsYouStale = false
    /// The scope the things below the views were last worked out for (`followScope`).
    @ObservationIgnored var followedScope: AssistantScope?
    /// Each group's current assistant, as picked in the sidebar's switcher (`selectAssistantManager`): the manager's id,
    /// kept on this device across launches (`AssistantPickStore`). A group without one follows its hub's default manager.
    var assistantPicks: [String: String] = [:] {
        didSet { if assistantPicks != oldValue { AssistantPickStore.save(assistantPicks, folder: stateFolder) } }
    }
    /// The Persona settings each other manager's page read in this run (`managerKey`): shown again when it is picked, and
    /// all there is of it while it is offline. The default's are `assistantByGroup`, kept in the snapshot.
    @ObservationIgnored var assistantByManager: [String: APIClient.AssistantState] = [:]
    /// Moves on each change of this device's prefs saved from a page: a prefs read started before it is stale.
    @ObservationIgnored var notifyPrefsWrites = 0

    /// The hub's version and its updating itself: fetched on connect, then the `hub_update` events.
    var hubUpdate: HubUpdateStatus? {
        didSet {
            guard hubUpdate?.restarting == true, oldValue?.restarting != true else { return }
            // A hub that is not back after its confirmation window and the watchdog's rollback (5 min) is not updating
            // any more: stop saying so (a reconnect fetches the real state anyway).
            hubRestartTimeout?.cancel()
            hubRestartTimeout = Task { [weak self] in
                try? await Task.sleep(for: .seconds(300))
                guard !Task.isCancelled, let self, self.hubUpdate?.restarting == true else { return }
                self.hubUpdate = nil
            }
        }
    }
    @ObservationIgnored var hubRestartTimeout: Task<Void, Never>?

    /// Manual mark as read (#7356, `ReadSettings`): each paired hub's switch as last known, by group, kept for the next
    /// launch so a chat reopened before its hub answers is not marked seen. Read on each group's connect, then the
    /// `read_settings` events. A session is gated by its own group's value (`manualRead(in:)`).
    var readSwitch = ReadSwitchSync(
        values: UserDefaults.standard.dictionary(forKey: AppModel.manualReadKey) as? [String: Bool] ?? [:]) {
        didSet {
            guard readSwitch.values != oldValue.values else { return }
            UserDefaults.standard.set(readSwitch.values, forKey: Self.manualReadKey)
            for group in Set(readSwitch.values.keys).union(oldValue.values.keys)
            where readSwitch.manual(in: group) != oldValue.manual(in: group) {
                manualReadChanged(group)
            }
        }
    }
    static let manualReadKey = "persona.manualRead.byGroup"
    /// The switch of the hub Settings shows (the hub-level pages' group).
    var manualRead: Bool { manualRead(in: hub?.group ?? "") }
    func manualRead(in group: String) -> Bool { readSwitch.manual(in: group) }
    /// The hub's answer about its switch, for Settings (the hub-level group's): nil until it answered.
    var readSettingsState: ReadSettingsState?

    /// Reads `group`'s switch (the hub-level group's when nil). The hub's own route: no assistant pick.
    func refreshReadSettings(_ group: String? = nil) async {
        guard let group = group ?? hub?.group, let api = link(group)?.api,
              let token = readSwitch.startRead(group) else { return }
        let answer: ReadSettings?
        do { answer = try await api.readSettings() } catch { return } // the next connect asks again
        guard readSwitch.finishRead(group, token: token, manual: answer?.manual) else { return }
        if group == hub?.group {
            readSettingsState = ReadSettingsState(supported: answer != nil, canWrite: answer?.canWrite ?? false)
        }
    }

    /// Settings' switch (the hub-level group's): shown at once, put back (and the error shown) when the hub refuses.
    func setManualRead(_ on: Bool) async {
        guard let group = hub?.group, let api = link(group)?.api else { return }
        let before = manualRead(in: group)
        let token = readSwitch.startWrite(group, manual: on)
        var answer: Bool?
        do { answer = try await api.setManualRead(on).manual } catch { show(error) }
        if readSwitch.finishWrite(group, token: token, manual: answer, before: before) {
            await refreshReadSettings(group)
        }
    }

    /// On: what this app marked by looking in that group, and its hub has not recorded yet, no longer counts (the hub
    /// ignores such a mark now); rows keep the hub's state, so a read the hub recorded stays read. Off: the chat on
    /// screen is seen, as opening it would.
    func manualReadChanged(_ group: String) {
        guard manualRead(in: group) else {
            if let key = visibleSession, key.group == group { sawChat(key) }
            return
        }
        if !seenOutbox.dropLooks(group: group).isEmpty { seenRevision &+= 1 }
    }

    /// This app's build (CFBundleVersion).
    static let appBuild = Int(Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String ?? "") ?? 0
    /// Retains WS/HTTP incompatibility after disconnect so update prompts do not depend on a live socket.
    var hubCompat: HubCompat {
        if let live = hub?.live, live.incompatible != .ok { return live.incompatible }
        return HubCompat.of(hubHello, appBuild: Self.appBuild)
    }
    /// The lines over the Agents list the user closed (`HubNotice.dismissKey`), the last few. Written only on a tap.
    var hubNoticeDismissed: [String] = UserDefaults.standard.stringArray(forKey: "hubNotice.dismissed") ?? []
    func dismissHubNotice(_ key: String) {
        hubNoticeDismissed = Array((hubNoticeDismissed.filter { $0 != key } + [key]).suffix(8))
        UserDefaults.standard.set(hubNoticeDismissed, forKey: "hubNotice.dismissed")
    }
    /// The one line about the hub over the Agents list, if any (docs/operations/hub-update.md「In the App」).
    var hubNotice: HubNotice? { isDemo ? nil : HubNotice.of(hubUpdate, compat: hubCompat, dismissed: hubNoticeDismissed) }
    /// Phone Muted: this device's NotifyPrefs.muteWhileDesktop, shown on that banner.
    var muteWhileDesktop = false
    @ObservationIgnored var muteWrites = 0
    /// The Files and Git panes' live refresh (#3089): what they watch, told to each group's hub over its socket.
    @ObservationIgnored lazy var fsLive = FsLive(send: { [weak self] group, msg in self?.socket(group)?.send(msg) },
                                                            isOpen: { [weak self] group in self?.isLive(group) ?? false })

    /// The hub-level group's socket is up.
    var isLive: Bool { live.state == .connected }
    /// A group's socket is up.
    func isLive(_ group: String) -> Bool {
        #if DEBUG
        if let linksUpForTests { return linksUpForTests }
        #endif
        return socket(group)?.state == .connected
    }

    var subscribed: [SessionKey] { Array(subscribers.keys) }


    // MARK: Events

    func didConnect(_ group: String) {
        guard let link = link(group) else { return }
        #if DEBUG || PERF_SIGNPOST
        PerfTrace.event("Connected")
        #endif
        #if os(iOS)
        if replySpeech?.key.group == group { replySpeech?.reconnecting() }
        #endif
        registerPhone(link)
        // Phone tool results answered while the socket was down: the hub matches them to their calls by call_id (#4456).
        toolResults.flush(group: group, on: link.live)
        // Items the Handle Notification shortcut kept while this hub could not be reached (#3848).
        if let api = api(group) { Task { await ShortcutItemFlow.flush(api) } }
        #if os(iOS)
        if group == hub?.group { Task { _ = await HealthOfflineCacheSync.shared.retryPending(model: self) } }
        #endif
        // The hub resumed its broadcasts (docs/operations/hub-restart.md): what this app missed follows the hello, and the
        // connection's snapshot (machines, sessions, pending interactions) is whole: nothing to fetch again, no Updating….
        let plan = ReconnectPlan(resumed: link.live.resumed)
        // Manual mark as read (#7356): each hub's own switch, read again on every connect (another device may have flipped it)
        Task { await refreshReadSettings(group) }
        // A resumed socket can have missed the last total too. Reserve the read before the first replayed push.
        if link.refreshSidebarOnConnect {
            let totals = AssistantSidebarTotals()
            link.sidebarTotals = totals
            if group == hub?.group, let api {
                let sequence = beginAssistantSettingsRead()
                let generation = assistantPageGeneration
                Task {
                    guard let state = try? await api.assistantSidebar(),
                          generation == assistantPageGeneration, showsPage(of: api) else { return }
                    totals.snapshot(state.sidebar, from: state.manager, requested: api.shownManager,
                                    defaultID: managerRoster?.defaultID, sequence: sequence)
                }
            }
        }
        link.refreshSidebarOnConnect = true
        if group == hub?.group {
            #if os(iOS)
            refreshStarred()
            refreshAssistantNotifications()
            #endif
            // The hub's version and whether an update is out or under way (an older hub has no such page: nil).
            Task { hubUpdate = try? await api?.hubUpdate() }
            if plan.refetch {
                Task { await personas.refresh(api) }
                LarkSync.shared.reconnected()
                InboxStore.shared.reload()
                TodoStore.shared.reloadAutomatically() // a reconnect is not the owner's read
                TasksStore.shared.reconnected()
                SavedPromptStore.shared.reload()
            }
        }
        if plan.refetch { AgentSync.shared.schedule() }
        // A new socket is a new client for the hub: the Files / Git panes' folders are told again and refreshed (#3089).
        fsLive.reconnected(group: group)
        // Waiting messages get a whole minute on the new socket before they fail (`OutboxWait`).
        restartOutboxWaits(group)
        // Ports whose question failed while the hub was unreachable are asked again (#4302).
        portPresence.reconnected(group: group)
        // Paths whose lookup failed while the hub was unreachable are looked up again (#4352).
        filePresence.reconnected(group: group)
        let mine = subscribed.filter { $0.group == group }
        // Updating… until the open chats' backlog and the pending interactions are in (ConnectionStatus); nothing when
        // resumed (an empty catch-up only lets the outbox go).
        connection.startCatchUp(group, plan.refetch ? [Self.interactionsPart(group)] + mine.map(Self.catchUpPart) : [])
        for key in mine {
            #if os(iOS)
            if UIDevice.current.userInterfaceIdiom == .phone { pendingSpeechBacklog.insert(key) }
            #endif
            updateLiveStatus(key, nil, working: false, subscribed: false)
            #if DEBUG
            _ = chat(key).apply(.event(.reconnected))
            #endif
            deltas.drop(key)
            // A delta that cleared it may have been lost with the old socket. A resumed hub sends the current one
            // right after the catch-up, so the answer goes on being written instead of blanking for a moment.
            if plan.refetch { chat(key).dropLive() }
            link.live.send(subscribeMessage(key))
            // After a full refresh the chat also reads what came after its `covered` itself, as the web does (#4315):
            // the subscription's backlog is the only other way those lines arrive, and it can fail (the node not back
            // yet after a hub restart answers it with an error frame) or never come. Messages sent from another device
            // while this socket was down then stayed missing until the next push. Both merge by id and seq, and `fill`
            // collapses concurrent reads for the chat. A chat with nothing yet gets its latest page from the subscription.
            if plan.refetch, chat(key).covered > 0 {
                let store = chat(key)
                Task { await fill(key, shouldApply: { self.isSubscribed(key) && self.existingChat(key) === store }) }
            }
        }
        guard plan.refetch else { return }
        // Questions answered on the computer while the socket was down are gone from the hub: drop their cards.
        Task {
            defer { connection.caughtUp(Self.interactionsPart(group)) }
            let asked = Date.now
            guard let ixs = try? await api(group)?.interactions() else { return }
            replaceInteractions(group, ixs, askedAt: asked)
            summariesChanged()
        }
    }

    static func catchUpPart(_ key: SessionKey) -> String { "chat:\(key.path)" }
    static func interactionsPart(_ group: String) -> String { group.isEmpty ? "interactions" : "interactions:\(group)" }

    /// Each group's latest phone registration: the one whose answer is sent (registerPhone).
    @ObservationIgnored var phoneRegistrations: [String: Int] = [:]

    /// Offers this phone's tools to every group's hub (their assistants may call them).
    func registerPhone() {
        refreshHealthRelays()
        for link in links { registerPhone(link) }
    }

    func refreshHealthRelays() {
        let active = hub?.group
        for link in links {
            if link.group == active {
                link.refreshHealthRelay()
            } else {
                link.stopHealthRelay(notifyHub: true, forgetConsent: true)
            }
        }
    }

    func registerPhone(_ link: HubLink) {
        if link.isDemo { return } // nobody would call the phone's tools
        phoneRegistrations[link.group, default: 0] += 1
        let mine = phoneRegistrations[link.group]
        Task {
            // EventKit is asked off the main thread (#1337); a newer registration (a switch turned meanwhile) wins.
            let eventKit = await CalendarAccess.statusesOffMain()
            guard phoneRegistrations[link.group] == mine else { return }
            sendPhoneRegistration(link, tools: PhoneToolRegistry.enabledSpecs(eventKit: eventKit, healthLoaded: link.loadsHealth))
        }
    }

    func sendPhoneRegistration(_ link: HubLink, tools: [ToolSpec]) {
        var tools = tools
        #if DEBUG
        // Simulator automation (scripts/app/sim.sh) must not take the real iPhone's phone_* tool calls.
        let automation = UserDefaults.standard.string(forKey: "pairURL") != nil
        if automation { tools = [] }
        tools += RuntimeCLI.hubToolSpecs(features: link.features) // the runtime CLI over the hub, when switched on
        if automation && tools.isEmpty { return }
        #endif
        guard let data = try? JSON.encoder.encode(tools),
              let arr = try? JSONSerialization.jsonObject(with: data) else { return }
        #if targetEnvironment(simulator)
        let simulator = true
        #else
        let simulator = false
        #endif
        link.live.send(Self.registration(deviceName: UIDevice.current.name, tools: arr, simulator: simulator, deviceID: PushRegistrar.deviceID))
    }


    /// Turns Phone Muted on or off: optimistic, only this one setting is written (the PUT merges), and only the latest
    /// switch's answer counts (a quick on → off must not end on whichever reply came last).
    func setMuteWhileDesktop(_ on: Bool) async {
        guard let api else { return }
        muteWrites += 1
        let mine = muteWrites
        muteWhileDesktop = on
        do {
            let saved = try await api.setMuteWhileDesktop(device: PushRegistrar.deviceID, on).muteWhileDesktop
            guard mine == muteWrites else { return }
            muteWhileDesktop = saved
            Haptics.success()
        } catch {
            guard mine == muteWrites else { return }
            muteWhileDesktop = !on
            show(error)
        }
    }

    /// Sign Out a desktop: revokes its device token; the hub closes its connection and says it is gone (desktops event).
    func signOutDesktop(_ d: DesktopDevice) async {
        guard let api, d.canSignOut else { return }
        do {
            try await api.revokeToken(d.device)
            Haptics.success()
        } catch {
            show(error)
        }
    }

    #if DEBUG
    /// `-showDesktopSample YES|link|links|both`; nil when absent or NO.
    static var desktopSample: String? {
        let value = UserDefaults.standard.string(forKey: "showDesktopSample")
        return (["link", "links", "both"].contains(value) || UserDefaults.standard.bool(forKey: "showDesktopSample")) ? value : nil
    }
    #endif

    /// How this device introduces itself to the hub. The iPhone is the phone (its phone_* tools, the wake pushes when
    /// it is away); a Mac is a desktop, like WeChat's 「Mac 微信已登录」 (hub/desktops.go, docs/apple/mac.md「Mac is a desktop, not a phone」):
    /// registered as the phone it took every phone_* call and kept the hub from waking the iPhone.
    /// `deviceID` is the phone's id for pushes: while it is connected the hub sends its Live Activity no pushes, the app
    /// draws it from the fleet events (hub/liveactivity.go).
    nonisolated static func registration(deviceName: String, tools: Any, simulator: Bool, deviceID: String = "") -> [String: Any] {
        ["type": "register_phone", "device_name": deviceName, "tools": tools, "simulator": simulator, "device_id": deviceID]
    }

    /// Streamed replies drawn at most 5 times a second (`DeltaPacer`).
    @ObservationIgnored var deltas = DeltaPacer()
    /// Session lists received and not applied yet (`applyPendingSessions`), by machine.
    @ObservationIgnored var pendingSessions: [MachineRef: [Session]] = [:]
    var deletedConversations: Set<SessionKey> = []

    func isDeletedConversation(_ key: SessionKey) -> Bool { deletedConversations.contains(key) }

    /// Record the deletion before projecting any rows. An older page or queued socket update may still hold the chat.
    func keepingUndeletedConversations(_ rows: [Session], fallback: SessionKey? = nil) -> [Session] {
        for row in rows where row.deleted == true { landDeletedConversation(row.key, fallback: fallback) }
        guard !deletedConversations.isEmpty else { return rows }
        return rows.filter { $0.deleted != true && !isDeletedConversation($0.key) }
    }

    func landDeletedConversation(_ key: SessionKey, fallback: SessionKey? = nil) {
        guard deletedConversations.insert(key).inserted else { return }
        let ref = key.machineRef
        if let pending = pendingSessions[ref] {
            pendingSessions[ref] = pending.filter { $0.key != key }
        }
        retainedSessionKeys.remove(key)
        clearMissingSessionDetail(key)
        endDetailSubscription(key)
        if sessionIndex[key]?.unlisted == true { publishSessionDetail(nil, for: key) }
        assistantItemManagers[key] = nil
        if let list = sessionsByMachine[ref], list.contains(where: { $0.key == key }) {
            sessionsByMachine[ref] = list.filter { $0.key != key }
        }
        func withoutConversation(_ state: APIClient.AssistantState?) -> APIClient.AssistantState? {
            guard var state else { return nil }
            let defaultMachine = state.machineID
            state.conversations.removeAll { row in
                row.sessionID == key.sessionID && (row.machineID.isEmpty ? defaultMachine : row.machineID) == key.machineID
            }
            state.pinnedConversations.removeAll { $0.conversationId == key.sessionID }
            state.leaders?.removeAll { $0 == key.sessionID }
            return state
        }
        conversationPinsPending.clearAll(id: key.sessionID)
        conversationGroupsPending.clearAll(id: key.sessionID)
        assistantByGroup[key.group] = withoutConversation(assistantByGroup[key.group])
        for manager in assistantByManager.keys where manager.hasPrefix(Self.managerKey(key.group, "")) {
            assistantByManager[manager] = withoutConversation(assistantByManager[manager])
        }
        if key.group == hub?.group, let updated = withoutConversation(assistantConfig), updated != assistantConfig {
            assistantRoleSnapshotSequence &+= 1
            assistantConfig = updated
        }
        if assistantCurrent == key {
            let main = fallback ?? assistantMain
            let next = main.flatMap { $0.group == key.group && !isDeletedConversation($0) ? $0 : nil }
            #if os(iOS)
            if usesPhoneChats { phoneChats.returnToMain(next, in: self) }
            else { assistantCurrent = next }
            #else
            assistantCurrent = next
            #endif
            if assistantCurrent == nil, key.group == hub?.group {
                // Another device can replace the main chat and then delete the former main before we read the new route.
                let page = assistantPageGeneration, navigation = assistantNewChat
                Task {
                    guard page == assistantPageGeneration, navigation == assistantNewChat, assistantCurrent == nil else { return }
                    await refreshAssistant()
                    guard page == assistantPageGeneration, let main = assistantMain, !isDeletedConversation(main) else { return }
                    selectAssistantMain(after: navigation)
                }
            }
        }
        if openChat == key { openChat = nil }
        if Self.rememberedChat == key.path { Self.rememberChat(nil) }
        if composerFocus == key { composerFocus = nil }
        if !bootDraftsLoaded {
            bootDraftsTouched.insert(key)
            bootContextsTouched.insert(key)
            bootCommentsTouched.insert(key)
            pendingBootDraftsSave = true
            pendingBootContextsSave = true
            pendingBootCommentsSave = true
        }
        if drafts[key] != nil { drafts[key] = nil }
        if composerContexts[key] != nil { composerContexts[key] = nil }
        if composerComments[key] != nil { composerComments[key] = nil }
        composerInbox[key] = nil
        heldAttachments[key] = nil
        forgetLiveConversation(key)
        dropChat(key)
        // A session id can stay live through another open chat key or a machine row on a retained group. Count both so
        // deleting one reference only installs a group-scoped guard and never blocks the shared conversation elsewhere.
        let keepsTimeline = hasRetainedChatKey(sharing: key.sessionID)
            || hasRetainedReference(to: key.sessionID, outside: [key.group])
        TasksStore.shared.forget(conversation: key.sessionID, group: key.group, keepingTimeline: keepsTimeline)
        ChatCache.queueRemoval(group: key.group, key: key, in: stateFolder)
        AssistantViewsStore.shared.forget(conversation: key.sessionID, group: key.group)
        saveOutbox()
        saveSnapshot()
    }

    func forgetLiveConversation(_ key: SessionKey) {
        cancelItemsAutoRetry(key)
        deltas.drop(key)
        sessionRegistry.clearLiveStatus(key)
        if isSubscribed(key) {
            connection.caughtUp(Self.catchUpPart(key))
            socket(key.group)?.send(["type": "unsubscribe", "machine_id": key.machineID, "session_id": key.sessionID])
        }
    }
    let sessionLists = RuntimeSessionLists()
    @ObservationIgnored var sessionsFlushScheduled = false
    /// Agents marked seen that the hub has not taken yet (#1588): shown seen, sent again until it has.
    @ObservationIgnored var seenOutbox = SeenOutbox()
    @ObservationIgnored var seenCheckScheduled = false
    /// How long session lists wait for the rest of a burst: under a frame and a half, too short to see.
    static let sessionsCoalesce: TimeInterval = 0.025

    func applyPendingSessions() {
        sessionsFlushScheduled = false
        let pending = pendingSessions
        guard !pending.isEmpty else { return } // landed early (`landPendingSessions`)
        pendingSessions = [:]
        let landing = SDKOperations.beginLanding("ws", "sessions")
        defer { SDKOperations.endLanding(landing, rows: pending.values.reduce(0) { $0 + $1.count }) }
        applySessions(pending)
    }

    /// Lands the session lists that came and wait for the rest of their burst now: a request that reads its session right
    /// after it returns sees what the hub pushed meanwhile (`setUltracode`).
    func landPendingSessions() {
        guard !pendingSessions.isEmpty else { return }
        applyPendingSessions()
    }

    /// Machines' new session lists, whether they came whole (`sessions`) or as a delta (`sessions_delta`): the pages
    /// update once for the lot, and only when a list really changed; the notifications, the watch and the chats kept
    /// current in the background (`AgentSync`) follow them. The one place the lists land (msg-render's SessionStore
    /// replaces its inside, docs/apple/ios-state.md).
    func applySessions(_ byMachine: [MachineRef: [Session]], complete: Bool = true, observeAgentSwitch: Bool = true) {
        let sanitized = byMachine.mapValues { keepingUndeletedConversations($0) }
        if complete { reconcileHeldRetries(sanitized) }
        let marksBefore = seenOutbox.marks.count
        let byMachine = seenOutbox.land(sanitized, at: Date(), dropMissing: complete)
        if seenOutbox.marks.count != marksBefore { seenRevision &+= 1 }
        var lists = sessionsByMachine
        var olds: [(old: [Session], new: [Session])] = []
        for (machineID, list) in byMachine {
            let old = lists[machineID] ?? []
            guard old != list else { continue } // the same rows again: no transition, nothing new for AgentSync (#4683)
            invalidateDetails(on: machineID, from: old, to: list)
            lists[machineID] = list
            olds.append((old, list))
        }
        if lists != sessionsByMachine {
            sessionsByMachine = lists
            if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
        }
        // WatchSync drops unchanged content; repeated calls still drive its freshness resend and the widget writer.
        summariesChanged()
        var effortSettled = false
        var withdrawnSettled = false
        for (old, new) in olds {
            for session in new {
                if let withdrawn = session.withdrawnQueuedIDs, !withdrawn.isEmpty,
                   chats[session.key]?.settleWithdrawnQueued(withdrawn) == true {
                    withdrawnSettled = true
                }
                if let effort = session.pendingEffort {
                    if effortRequests[session.key] == nil { updateOutboxEffort(session.key, to: effort) }
                    if session.effortChangeFailed == true, visibleSession == session.key,
                       old.first(where: { $0.key == session.key })?.effortChangeFailed != true {
                        toast = Toast(String(localized: "Couldn't change thinking effort. Choose it again to send waiting messages."), style: .error)
                    }
                } else if existingChat(session.key)?.pending.contains(where: { $0.state == .waiting && $0.requiredEffort != nil }) == true {
                    effortSettled = true
                }
            }
            for session in new where session.status != .working {
                updateLiveStatus(session.key, nil, working: false, subscribed: isSubscribed(session.key))
            }
            for session in new where session.assistant == true {
                chats[session.key]?.updateQueuePhotoMarks(queued: session.queued, own: session.ownQueuedCount)
            }
            for session in new where missingSessionDetails.contains(session.key) {
                clearMissingSessionDetail(session.key)
            }
            if !stoppedAgentResumeErrors.isEmpty {
                for session in new where session.canSend {
                    stoppedAgentResumeErrors.removeValue(forKey: session.key)
                }
            }
            notifyTransitions(old: old, new: new)
            AgentSync.shared.sessions(new)
        }
        if withdrawnSettled { saveOutbox() }
        if effortSettled { flushOutbox() }
        #if canImport(PersonaAgentSwitch)
        if observeAgentSwitch, !olds.isEmpty {
            let grouped = Dictionary(grouping: olds.flatMap(\.new), by: \.group)
            for (group, rows) in grouped {
                agentSwitch.observeCompleteRows(rows, group: group, hubFeatures: features(group), onFollow: handleAgentSwitchFollow)
            }
        }
        #endif
        readSettingsForNewTaskConversations(olds)
        // A link may have opened a child before this list held its parent. Once the parent row is here, that page is
        // the parent's. An ordinary open is not a child, so a list update does not move it.
        if !olds.isEmpty {
            redirectFoldedOpenChat()
            #if os(iOS)
            phoneChats.reconcile(in: self)
            #endif
        }
    }

    func redirectFoldedOpenChat() {
        // A parked earlier `engine_history` leg opens its active session once the list arrives (#23393).
        if let shown = openChat, latest(shown)?.isArchivedAgent != true, let active = activeEngineHistoryHome(shown), active != shown {
            moveDraft(from: shown, to: active)
            open(active)
            return
        }
        // A side session asked for before its parent was listed: its parent's chat, with the side shown (#7944).
        if let shown = openChat, sideFold.home[shown] != nil {
            openChat = shown
            return
        }
        guard let shown = openChat, let home = localChildHome(shown), home.key != shown else { return }
        moveDraft(from: shown, to: home.key)
        open(home.key, reveal: home.childID, revealKey: home.childKey)
    }

    /// Conversations the assistant settings were read again for (`readSettingsForNewTaskConversations`): once each.
    @ObservationIgnored var taskConversationsAskedFor: Set<String> = []

    /// The hub makes its background supervisor on first use, usually while the app is open (#5083): its conversation
    /// arrives as any other, and only the assistant settings say it is the built-in one. A task's conversation the
    /// settings held do not list has them read again, once, so its row never offers Archive, Pin or End for longer
    /// than that request takes. Nothing is read before the settings were read at all, or for another hub's sessions.
    func readSettingsForNewTaskConversations(_ changes: [(old: [Session], new: [Session])]) {
        guard let held = assistantConfig, let group = hub?.group, assistantShows(nil) else { return }
        var unread: [String] = []
        for (old, new) in changes where new.first?.machineRef.group == group {
            unread += Self.unreadTaskConversations(old: old, new: new, held: held)
        }
        unread.removeAll { taskConversationsAskedFor.contains($0) }
        guard !unread.isEmpty else { return }
        taskConversationsAskedFor.formUnion(unread)
        Task { await refreshAssistant() }
    }

    /// The assistant's task conversations (`origin: "task"`) new in `new` that `held` neither lists nor names as the
    /// background supervisor: the ones the settings may have something to say about.
    static func unreadTaskConversations(old: [Session], new: [Session], held: APIClient.AssistantState) -> [String] {
        let tasks = new.filter { $0.assistant && $0.origin == "task" && !held.isBackgroundSupervisor($0.sessionID) }
        guard !tasks.isEmpty else { return [] }
        let had = Set(old.map(\.sessionID)).union(held.conversations.map(\.sessionID))
        return tasks.map(\.sessionID).filter { !had.contains($0) }
    }

    /// The complete fallback is authoritative on a list-negotiated hub. Older delta sockets retain their live rows
    /// while REST fills history, including a snapshot still waiting for the burst flush.
    /// `manager` is the list query's filter when the landing is one assistant's sessions only (`sessions_manager`);
    /// nil or empty means every manager, and a missing held row is dropped as before.
    func landCompleteSessionList(_ rows: [Session], group: String, manager: String? = nil) {
        let rows = keepingUndeletedConversations(rows)
        var updates = Dictionary(grouping: rows, by: \.machineRef)
        let delta = socket(group)?.state == .connected && features(group).contains(SessionPatch.feature) && !features(group).contains("sessions_list")
        for (ref, list) in updates {
            updates[ref] = SessionPatch.refreshed(list, over: sessionsByMachine[ref] ?? [], connectedToDeltaHub: delta)
            if let pending = pendingSessions[ref] {
                pendingSessions[ref] = SessionPatch.refreshed(list, over: pending, connectedToDeltaHub: delta)
            }
        }
        for ref in sessionsByMachine.keys where ref.group == group && updates[ref] == nil { updates[ref] = [] }
        if !delta {
            for ref in pendingSessions.keys where ref.group == group && updates[ref]?.isEmpty != false { pendingSessions[ref] = [] }
        }
        // A filtered landing would clear another manager's open chat from the index (#8748). Keep only those other-
        // manager held rows; a row of this filter that really left the list (deleted, archived) still drops.
        retainHeldSessionRows(&updates, group: group, manager: manager)
        applySessions(updates)
    }

    /// Keys of chats this group is still showing or streaming: candidates to keep across a filtered complete landing.
    func heldSessionKeys(group: String) -> Set<SessionKey> {
        var keys = Set(subscribers.keys.filter { $0.group == group })
        if let open = openChat, open.group == group { keys.insert(open) }
        if let visible = visibleSession, visible.group == group { keys.insert(visible) }
        if let currentStore, currentStore.group == group { keys.insert(currentStore) }
        for shown in shown where shown.key.group == group { keys.insert(shown.key) }
        return keys
    }

    /// Keep an open/subscribed row only when this landing filtered by `manager` and the row's own manager is a
    /// different nonempty id, with its space's other tabs of that manager (`keepSpaceMates`). An unfiltered landing, or
    /// one for the row's manager, leaves removals as they are.
    /// Keys kept here are remembered so `sessions_list` can refresh them on a complete hub (#8748).
    func retainHeldSessionRows(_ updates: inout [MachineRef: [Session]], group: String, manager: String?) {
        let held = heldSessionKeys(group: group)
        retainedSessionKeys = retainedSessionKeys.filter { $0.group != group || held.contains($0) }
        guard let filter = manager, !filter.isEmpty else {
            // Unfiltered landing is authoritative for every manager: nothing stays "retained across a filter".
            retainedSessionKeys = retainedSessionKeys.filter { $0.group != group }
            return
        }
        for key in held {
            if updates[key.machineRef]?.contains(where: { $0.sessionID == key.sessionID }) == true {
                retainedSessionKeys.remove(key)
                continue
            }
            guard let row = sessionsByMachine[key.machineRef]?.first(where: { $0.sessionID == key.sessionID }),
                  !row.unlisted, let rowManager = row.manager, !rowManager.isEmpty, rowManager != filter else {
                retainedSessionKeys.remove(key)
                continue
            }
            updates[key.machineRef] = Self.replacing(row, in: updates[key.machineRef] ?? [])
            retainedSessionKeys.insert(key)
            keepSpaceMates(of: row, on: key.machineRef, manager: rowManager, in: &updates)
        }
    }

    /// The rows the app has of a kept chat's space that are its manager's too: the chat's tab strip lists them
    /// (`siblings(of:)`), and this landing left them out for the same reason it left out the chat. Without them a chat of
    /// another manager opened from outside (a launch onto it, a notification) showed only its own tab once the current
    /// assistant's list landed (#21412). They go with the chat: the next filtered landing after it is closed drops them.
    func keepSpaceMates(of row: Session, on ref: MachineRef, manager: String, in updates: inout [MachineRef: [Session]]) {
        guard let space = row.spaceKey else { return }
        for mate in sessionsByMachine[ref] ?? [] where mate.sessionID != row.sessionID && mate.spaceKey == space && mate.manager == manager {
            guard updates[ref]?.contains(where: { $0.sessionID == mate.sessionID }) != true else { continue }
            updates[ref] = Self.replacing(mate, in: updates[ref] ?? [])
        }
    }

    func scheduleSessionsFlush() {
        guard !sessionsFlushScheduled else { return }
        sessionsFlushScheduled = true
        DispatchQueue.main.asyncAfter(deadline: .now() + Self.sessionsCoalesce) { [weak self] in self?.applyPendingSessions() }
    }

    /// A display copy is another place to answer the same request, not another arrival to announce.
    static func announcesInteraction(_ ix: Interaction, replacing previous: Interaction?) -> Bool {
        !ix.isDisplayMirror && Delegated.announces(ix, replacing: previous)
    }

    /// The copies of a hub's features kept outside its link, from a hello or the `features_changed` that replaces it.
    func readFeatures(_ features: Set<String>, group: String, isHub: Bool) {
        // The hub may turn modules off, or on again (#13849, docs/apple/ios.md "Modules"); kept per hub.
        ModuleState.shared.heard(features, from: group, isHub: isHub)
        agentSwitch.updateHubFeatures(group, features: features)
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        if isHub { SidebarNavigationController.shared.noteHubFeatures(features, authoritative: true) }
        #endif
    }

    func handle(_ ev: ServerEvent, group: String) {
        #if DEBUG || PERF_SIGNPOST
        PerfTrace.push(Self.perfName(ev))
        #endif
        let landing = SDKOperations.beginLanding("ws", Self.landKind(ev))
        defer { SDKOperations.endLanding(landing) }
        let isHub = group == hub?.group
        switch ev {
        case .hello(let hello):
            #if os(iOS)
            if isHub { refreshPageVisibility() }
            #if canImport(PersonaNavigationSchedules)
            if isHub { syncNavigationBinding(refresh: true) }
            #endif
            #endif
            let previousSurfaceCapabilities = extensionSurfaceCapabilities
            let hadHealth = link(group)?.loadsHealth
            link(group)?.received(hello)
            #if os(iOS)
            if isHub { refreshSavedPromptPlacements(reconnect: true) }
            #endif
            countsHello(hello, group: group)
            if let link = link(group), !link.isDemo { Task { await link.agentsDisplay.refresh() } }
            readFeatures(Set(hello.features), group: group, isHub: isHub)
            if isHub { RecordingModule.tellSurfaces() } // the watch, the widgets and the control follow the recording module too (#15214)
            #if os(iOS)
            if let link = link(group) {
                HealthBackgroundEligibility.shared.recordHello(
                    group: group,
                    hubID: hello.hubID,
                    features: Set(hello.features),
                    isActiveHub: isHub,
                    isDemo: link.isDemo
                )
            }
            if isHub {
                HealthSummaryObserver.shared.sync()
                HealthSampleWatcher.shared.start()
                if loadsHealth, hadHealth != true {
                    Task { await HealthSampleWatcher.shared.foreground() }
                }
                workoutReports.handleHello(model: self)
                Task { await HealthIntakeSync.shared.refresh(model: self) }
                Task { _ = await HealthOfflineCacheSync.shared.retryPending(model: self) }
            }
            #endif
            refoldSides() // this hub may fold side sessions now, or no longer (#7944)
            if let link = link(group), !link.isDemo { hydrateSessionListAfterHello(link) }
            // Whether this hub lists one manager's sessions may have come with this hello (`sessions_manager`).
            Task { await sessionLists.rescope(group, model: self) }
            if isHub { PersonalAgentSync.shared.received([]) }
            // Whether words can be looked up may have changed while the socket was down, or with this hello's features.
            if isHub { textLookup.refresh() }
            // The direction tree changes while the socket is down: read it again on every (re)connect (#4352).
            if isHub, let hubAPI = api { Task { await refreshDirectionTree(hubAPI) } }
            if isHub, let link = link(group) {
                if link.isDemo {
                    WebPublishingAvailability.shared.reset()
                } else {
                    WebPublishingAvailability.shared.refresh(api: link.api, group: group)
                }
            }
            // Its features say again whether this hub's filing routes are there (#11516), whichever hub is picked now; a
            // page open on the current hub reads again (`hubHellos`).
            DirectionFilings.shared.hello(group)
            if isHub { hubHellos += 1 }
            ExtensionUIRegistry.shared.invalidate(extension: HealthIntakeUI.id, ui: nil, group: group)
            // `assistant_pages` sent while the socket was down is gone: a hub with Dashboards has its places read again.
            if isHub, hubHellos > 1, hello.features.contains(DashboardsUI.feature) { extensionPlacesChanged() }
            ConversationTopicsStore.shared.reconnect(group: group, features: Set(hello.features), api: api(group))
            #if os(iOS)
            if isHub { HomeWidgetData.shared.intakeChanged() }
            // `meeting_live` events sent while the socket was down are gone: the meetings on screen are read again (#3862).
            if isHub {
                MeetingConversation.shared.reconnected()
                MeetingArtifacts.shared.reconnected()
                HubMeetingAttendance.shared.reconnected()
            }
            // The meeting flags a start without the app in front reads follow every hello, not only the Recordings page.
            if isHub, !hello.features.isEmpty {
                MeetingAttendanceDefaults.remember(hello: Set(hello.features), role: MeetingAttendees.hubDefault(self))
            }
            #endif
            Task { await refreshInAppTunnel(group) }
            let rosterRead = scheduleManagerRosterRefresh(group)
            // Back on the hub: an install that moved on while the connection was down shows where it is now (#3307).
            if isHub, Set(hello.features).hasExtensionFeature("operations") {
                Task {
                    await ExtensionOperations.shared.reload()
                    await rosterRead.value
                    if managerRoster != nil, let manager = assistantManagerID {
                        await ExtensionOperations.shared.reload(manager: manager)
                    }
                }
            }
            if isHub { flushErrorReports(group) } // the feature may have come or gone with this hello (#5621)
            if isHub, link(group)?.isDemo == false { learnedRecordingDay(hello) }
            #if os(iOS) || os(visionOS)
            // The first registration may precede hello. Revoke as well as add health tools on changes.
            var refreshPhone = hadHealth != link(group)?.loadsHealth
            #if DEBUG
            refreshPhone = refreshPhone || RuntimeCLI.overHub
            #endif
            if refreshPhone, let link = link(group) { registerPhone(link) }
            #endif
            #if DEBUG
            // `-showDesktopSample YES|link|links|both`: a Mac signed in, Persona Link on one computer, Persona Link on two, or a Mac
            // app with Persona Link on the same Mac and on a second computer (and Phone Muted on), for screenshots of the banner (the
            // demo hub sends no desktops).
            if let sample = Self.desktopSample, isHub {
                let app = DesktopDevice(device: "dev_sample", name: "MacBook Pro", since: Date().addingTimeInterval(-3600))
                let here = DesktopDevice(device: "", name: "MacBook Pro", since: Date().addingTimeInterval(-1200), kind: .link, machineID: "mbp")
                let other = DesktopDevice(device: "", name: "Mac Studio", since: Date().addingTimeInterval(-600), kind: .link, machineID: "studio")
                link(group)?.desktops = switch sample { case "link": [other]; case "links": [here, other]; case "both": [app, here, other]; default: [app] }
                muteWhileDesktop = true
            }
            #endif
            terminalStreams.notifyReconnected(group: group)
            learned(hello, group: group)
            if extensionSurfaceCapabilities != previousSurfaceCapabilities {
                syncExtensionSurfaces()
                pushWatchConfigs()
            }
            // Marks the last socket may have swallowed, or an HTTP request that failed, go again over this one.
            for key in seenOutbox.unanswered(group: group, at: Date()) { deliverSeen(key) }
        case .featuresChanged(let features, let owner):
            // The socket stayed up: only what follows from the features changes, nothing a screen reads on a hello.
            guard link(group)?.featuresChanged(features, uiPlacementsOwner: owner) == true else { return }
            #if os(iOS)
            if isHub { refreshSavedPromptPlacements() }
            #endif
            readFeatures(Set(features), group: group, isHub: isHub)
            refoldSides()
        case .counts(let message):
            if let link = link(group), let key = countsKey(for: link), navigationCounts.receive(message, from: key) {
                countBadges()
            }
        case .terminal(let key, let event):
            terminalStreams.dispatch(key, event: event)
        case .fsChanged(let machineID, let cwd, let dirs, let git):
            fsLive.received(group: group, machineID: machineID, cwd: cwd, dirs: dirs, git: git)
        case .machines(let list):
            // A machine that just came back: re-subscribe its open chats (their backlog failed while it was down).
            let wasOffline = Set(machines.filter { !$0.online && $0.group == group }.map(\.id))
            // Every view that names a machine reads the list: the same list again is no change.
            replaceMachines(group, list)
            if isHub { flushErrorReports(group) } // what a 5xx or no network kept goes again
            for m in list where m.online && wasOffline.contains(m.id) {
                for key in subscribed where key.machineRef == m.ref {
                    chat(key).error = nil
                    socket(group)?.send(subscribeMessage(key))
                }
            }
        case .sessionsList(let revision, let changes, let spaceOrder):
            sessionLists.invalidate(group, revision: revision, spaceOrder: spaceOrder)
            cardSessionsListChanged(group, changes)
            if let key = resolvingLink, key.group == group, changes?.names(key) != false { resolvingLink = nil }
            if isHub {
                followNeedsYou()
                if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
            }
            for key in subscribers.keys where key.group == group {
                if passesOver(key, revision: revision, changes: changes) {
                    Task { await refreshOpenChildren(key, hint: revision) }
                } else {
                    if changes?.names(key) != false { detailReads[key]?.listGeneration &+= 1 }
                    Task { if isSubscribed(key) { await refreshSessionDetail(key, listHint: revision) } }
                }
            }
        case .sessions(let machineID, let list):
            // A busy hub sends each machine's list on its own, one after another: they are applied together a moment
            // later, so the pages that read the sessions update once for the lot (one SwiftUI pass, not one a machine).
            let ref = MachineRef(group: group, id: machineID)
            let list = keepingUndeletedConversations(list)
            let old = pendingSessions[ref] ?? sessionsByMachine[ref] ?? []
            let snapshot = SessionPatch.snapshot(list, over: old, deltaHub: features(group).contains(SessionPatch.feature))
            invalidateDetails(on: ref, from: old, to: snapshot)
            pendingSessions[ref] = snapshot
            scheduleSessionsFlush()
        case .sessionsDelta(let machineID, let upsert, let remove):
            // Over the newest the app has: a list still waiting for the flush, or what is shown.
            let ref = MachineRef(group: group, id: machineID)
            let upsert = keepingUndeletedConversations(upsert)
            for id in remove {
                let key = SessionKey(group: group, machineID: machineID, sessionID: id)
                if resolvingLink == key { resolvingLink = nil }
                detailReads[key]?.listGeneration &+= 1
                detailAt[key] = nil
                if sessionIndex[key]?.unlisted == true {
                    publishSessionDetail(nil, for: key)
                    noteMissingSessionDetail(key)
                }
            }
            let base = pendingSessions[ref] ?? sessionsByMachine[ref] ?? []
            let next = SessionPatch.apply(base, upsert: upsert, remove: remove)
            invalidateDetails(on: ref, from: base, to: next)
            pendingSessions[ref] = next
            scheduleSessionsFlush()
        case .conversationDeleted(let key):
            landDeletedConversation(key)
        case .revs(let machineID, let revs):
            AgentSync.shared.revs(machine: MachineRef(group: group, id: machineID), revs)
        case .lark(let feedIDs, let settingsChanged, let account):
            // With a messaging source the same change comes as its own event (#2138): this one is the old API's.
            guard link(group)?.api.messagingSource == nil else { break }
            larkChanged(feedIDs, settingsChanged: settingsChanged, account: account, source: nil, isHub: isHub, group: group)
        case .messaging(let source, let conversations, let settingsChanged, let account):
            // Accept realtime changes from any registered `contributes.messaging` source on this hub.
            let knownSources = link(group)?.messagingSources ?? []
            let matchesSource = link(group)?.api.messagingSource == source || knownSources.contains { $0.id == source }
            guard matchesSource else { break }
            larkChanged(conversations, settingsChanged: settingsChanged, account: account.flatMap { Int($0) }, source: source, isHub: isHub, group: group)
        case .agents(let ids):
            if isHub { PersonalAgentSync.shared.received(ids) }
        case .agentsPrefs:
            if isHub { PersonalAgentSync.shared.receivedPrefs() }
        case .inbox:
            if isHub { InboxStore.shared.pushed() }
        case .todos:
            // Every report of a running Agent pushes this: the store spaces its reads and asks the revision first.
            if isHub {
                TodoStore.shared.pushed()
                if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
            }
        case .savedPrompts(let manager):
            // another device changed the list: only the shown assistant's is read again (#9436)
            guard isHub else { break }
            #if os(iOS)
            if let active = promptPlacementManager {
                if active == (manager ?? ManagerRoster.assistant) {
                    SavedPromptStore.shared.reload()
                    SavedPromptStore.shared.placements.recommendationChanged()
                }
                break
            }
            #endif
            if SavedPromptStore.concerns(eventManager: manager, shownManager: api?.shownManager) {
                SavedPromptStore.shared.reload()
            }
        case .messageReactions(let key, let manager, let history, let revision):
            #if os(iOS)
            if let hub = link(group) {
                hub.reactionSessions.changed(machine: key.machineID, session: key.sessionID, manager: manager,
                                            defaultID: hub.managerRoster()?.defaultID, history: history, revision: revision)
            }
            #endif
        case .starredMessages(let manager):
            #if os(iOS)
            if isHub { StarredStore.shared.invalidate(manager: manager) }
            #endif
        case .assistantNotifications(let manager):
            #if os(iOS)
            if isHub { AssistantNotificationsStore.shared.invalidate(manager: manager) }
            #endif
        case .assistantWatches(let manager):
            if isHub { assistantWatchesEvent = assistantWatchesEvent.next(manager: manager) }
        case .pushGrading(let enabled):
            #if os(iOS)
            if isHub { AssistantNotificationsStore.shared.handlePushGradingChanged(enabled: enabled) }
            #endif
        case .conversationTopics(let conversation, let version):
            ConversationTopicsStore.shared.invalidate(
                conversation: conversation,
                version: version,
                group: group,
                features: features(group),
                api: api(group)
            )
        case .assistantSidebar(let manager, let count):
            link(group)?.sidebarTotals.push(count, manager: manager, defaultID: managerRosters[group]?.defaultID,
                                            sequence: beginAssistantSettingsRead())
        case .assistantSettings(let manager):
            link(group)?.refreshBackgroundActivityPlacement()
            if isHub { assistantSettingsChanged(manager: manager) }
        case .modelProfile(let manager):
            if isHub, Self.assistantSettingsConcerns(eventManager: manager, shownManager: assistantManagerID,
                                                     defaultManager: managerRoster?.defaultID,
                                                     loadedManager: assistantConfig?.manager) {
                Task { await modelRoles.refreshIfLoaded() }
            }
        case .textLookupChanged:
            if isHub { textLookup.refresh() }
        case .personas:
            // The new tier's package is downloaded whole before the face changes. The list changed
            // just now: a refresh already under way may have asked before, so it is read again after that one (#2405).
            if isHub, let from = api { personas.packagesChanged(on: from) }
        case .look(let id, let effective):
            // Another device chose an avatar, or the hub went back to the default. Like every hub-level setting, the
            // avatar is the current hub's: another group's choice is its own (docs/protocol/multi-hub.md). The hub it
            // came from goes with it: when another group's became current before it is handled, it changes nothing.
            if isHub { personas.receive(id, effective: effective, api: api) }
        case .managers:
            // Settings › Managers reads the roster again (ManagersView watches this).
            if isHub { managersRevision += 1 }
            if isHub { textLookup.refresh() }
            scheduleManagerRosterRefresh(group)
        case .directions:
            // The direction tree changed (#4352): read it again. Its answer is the default manager's alone, so another
            // manager's page keeps what GET leaders gave it (docs/assistant/managers.md "Clients").
            if isHub, let hubAPI = api, assistantShows(nil) { Task { await refreshDirectionTree(hubAPI) } }
            if isHub, agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
        case .assistantPages:
            // Dashboards pages belong to the default assistant of the Hub that sent the event.
            if isHub { extensionPlacesChanged() }
        case .navigation(let data):
            #if os(iOS) && canImport(PersonaNavigationSchedules)
            if isHub { receiveNavigationEvent(data, group: group) }
            #else
            _ = data
            #endif
        case .uiPlacementsChanged(let event):
            // This belongs to the connection's public owner, independently of the shown assistant.
            link(group)?.uiPlacements.invalidate(event)
            #if os(iOS)
            if let hub = link(group), hub.hello.readOnly { hub.reactionSessions.refreshPlacement(hub) }
            if isHub, event.owner.managerId.rawValue == promptPlacementManager {
                SavedPromptStore.shared.placements.invalidate(event)
            }
            #endif
        case .healthStrength:
            if isHub { healthIntakeRevision += 1 }
            ExtensionUIRegistry.shared.invalidate(extension: HealthIntakeUI.id, ui: nil, group: group)
        case .healthIntake, .healthItems:
            if isHub { healthIntakeRevision += 1 }
            #if os(iOS)
            if isHub { HomeWidgetData.shared.intakeChanged() }
            if isHub { Task { await HealthIntakeSync.shared.refresh(model: self) } }
            #endif
            ExtensionUIRegistry.shared.invalidate(extension: HealthIntakeUI.id, ui: nil, group: group)
        case .assistantFeed(let item, let manager):
            if isHub {
                let owner = managerRoster?.isMulti == true ? (manager ?? ManagerRoster.assistant) : manager
                TasksStore.shared.received(item, group: group, manager: owner)
            }
        case .assistantView(let view):
            AssistantViewsStore.shared.receive(view, conversation: view.conversation, group: group)
        case .assistantViewBlock(let conversation, let key):
            AssistantViewsStore.shared.receiveBlocks([key], conversation: conversation, group: group)
        case .assistantViewAction(let conversation, let action):
            AssistantViewsStore.shared.receive(action, conversation: conversation, group: group)
        case .assistantSurfaceStream(let envelope, let rawFrame):
            AssistantViewsStore.shared.receiveSurface(envelope, rawFrame: rawFrame, group: group)
        case .taskPlan(var plan, let manager):
            if isHub {
                if plan.manager == nil {
                    plan.manager = managerRoster?.isMulti == true ? (manager ?? ManagerRoster.assistant) : manager
                }
                TasksStore.shared.received(plan)
            }
        case .fleet(let state):
            link(group)?.fleet = state
            LiveActivityController.shared.apply(mergedFleet())
        case .hubUpdate(let status):
            if isHub {
                let merged = hubUpdate?.mergingRedactedEvent(status) ?? status
                if hubUpdate != merged { hubUpdate = merged }
            }
        case .readSettings(let manual, let manager):
            // The hub's own switch (#7703) has no manager; a manager's would be one only the default may set.
            if manager == nil || (isHub && pushedBy(manager) == nil) { readSwitch.pushed(group, manual: manual) }
        case .desktops(let list):
            link(group)?.desktops = DesktopDevice.shown(list)
        case .extensionOperation(var op, let manager):
            // Each manager has its own copy of an extension (docs/assistant/managers.md "Clients"): what is pushed
            // counts only for the copy of the manager that sent it.
            op.manager = pushedBy(manager)
            if isHub { ExtensionOperations.shared.received(op) }
            // An install, upgrade or uninstall that ended may add or take away the lookup extension.
            if isHub, !op.isActive { textLookup.refresh() }
        case .extensionAuth(let id, let auth, let manager):
            if isHub { ExtensionAuthStore.shared.received(id, auth, manager: pushedBy(manager)) }
        case .pluginBadge(let plugin, let id, let badge, let manager):
            if isHub {
                ExtensionSlots.shared.received(plugin: plugin, id: id, badge: badge, group: group, manager: pushedBy(manager))
            }
        case .webBundleRevoked: break // Delivered directly to pages on this connection.
        case .extensionInvalidate(let ext, let id):
            ExtensionUIRegistry.shared.invalidate(extension: ext, ui: id, group: group)
            if isHub, ext == textLookup.state.extensionID { textLookup.refresh() }
            if ext == SubscriptionsUI.id { SubscriptionsRefresh.shared.changed() } // the entry rows' counts
            ExtensionWidgetReconciliation.invalidate(group: group, owner: ext, contribution: id)
        #if os(iOS)
        case .meetingLive(let recordingID, let changed, let revs):
            // Recordings sync with the hub-level group's hub: another group's meetings are none of this phone's.
            if isHub {
                MeetingConversation.shared.event(recordingID: recordingID, changed: changed, revs: revs)
                MeetingArtifacts.shared.handleLiveEvent(recordingID: recordingID, changed: changed, revs: revs)
                HubMeetingAttendance.shared.handleLiveEvent(recordingID: recordingID, changed: changed, revs: revs)
            }
        #else
        case .meetingLive:
            break // the meeting conversation is the iPhone's (#3862)
        #endif
        case .urgentCall(let id, let state):
            #if os(iOS)
            UrgentCallCenter.shared.changed(id: id, state: state)
            #endif
            _ = (id, state)
        case .sendReceipt(let receipt):
            guard let state = sendReceipts.received(receipt) else { break }
            if receipt.key.kind == .todo {
                // A to-do answer's final receipt settles its row while it was on its way (#25289).
                DecisionAnswers.shared.received(receipt.key, state)
            } else if case .session(let machineID, let sessionID) = receipt.target, let id = UUID(uuidString: receipt.key.id) {
                existingChat(SessionKey(group: receipt.key.group, machineID: machineID, sessionID: sessionID))?
                    .receiveSendReceipt(id, state: state)
            }
        case .items(let key, let items, let backlog, let hasMore, let span, let moreAfter, let tailBranches, let fallback, let batchMore):
            guard !isDeletedConversation(key) else { break }
            if backlog { connection.caughtUp(Self.catchUpPart(key)) }
            let store = chat(key)
            guard store.acceptsClearBoundary(span) else { break }
            #if os(iOS)
            if backlog {
                if moreAfter || batchMore, isSubscribed(key), UIDevice.current.userInterfaceIdiom == .phone { pendingSpeechBacklog.insert(key) }
                else { pendingSpeechBacklog.remove(key) }
            }
            if let replySpeech, replySpeech.key == key {
                replySpeech.received(items, backlog: backlog || pendingSpeechBacklog.contains(key))
            }
            #endif
            let hadTailBranches = !store.tailBranches.isEmpty
            // Subscribe backlogs from the end (`backlog && span.from == nil`) are authoritative latest pages carrying
            // the hub's `committed_to_seq` watermark (including explicit 0); routing them through `.latest` lets
            // `ChatStore` prune replaced synthetic tails when `committed_to_seq == 0` reconnects without `since_seq`.
            let gap = applyBatch(store, kind: backlog && span.from == nil ? .latest : .pushed, items: items, span: span,
                                 backlog: backlog, hasMore: hasMore, moreAfter: moreAfter, fallback: fallback,
                                 batchMore: batchMore)
            if backlog && !fallback && !moreAfter && !batchMore {
                cancelItemsAutoRetry(key, invalidateGeneration: false)
            }
            if let tailBranches { store.applyTailBranches(tailBranches, authoritative: true) }
            ChatTrace.shared.note(key, ChatTrace.batch(items, span: span, backlog: backlog, gap: gap, resets: store.resets, covered: store.covered))
            settle(key, gap)
            if !backlog, tailBranches == nil, hadTailBranches,
               items.contains(where: { $0.role == "user" && $0.kind == .text && $0.queued != true }) {
                Task { await refreshBranchOverlay(key) }
            }
            // The streamed message landed in the transcript: stop drawing its live copy (and the newer one kept back).
            // An agent's is matched against the newest items by the store itself (`ChatStore.agentStreamed`).
            if !store.liveIsAgents, store.landed(items, pending: deltas.pendingText(key)) {
                deltas.drop(key)
                ChatTrace.shared.note(key, "landed live=\(store.liveText.count)")
            } else if backlog, !store.liveIsAgents, !store.liveText.isEmpty {
                // A page of the subscription's catch-up is in: the assistant's live text the hub does not send again
                // after the last one is stale (#1966). Every page: a capped catch-up says more_after and the rest comes
                // another way, and the re-send or any delta cancels the fallback.
                ChatTrace.shared.note(key, "backlog live=\(store.liveText.count)")
                store.backlogArrived()
            }
        case .screen(let key, let text, let status):
            let c = chat(key)
            c.screen = text
            c.screenStatus = status
            c.screenUpdatedAt = .now
        case .live(let key, let live):
            guard !isDeletedConversation(key) else { break }
            let working = session(key).map { $0.status == .working } ?? true
            updateLiveStatus(key, live, working: working, subscribed: isSubscribed(key))
        case .delta(let key, let text):
            guard !isDeletedConversation(key) else { break }
            chat(key).heardStream()
            let newest = deltas.pendingText(key)
            // The stream's start and its end, not every delta (#3783).
            if text.isEmpty != chat(key).liveText.isEmpty {
                ChatTrace.shared.note(key, text.isEmpty ? "delta clear live=\(chat(key).liveText.count)" : "delta start")
            }
            // An agent's (a Claude session Persona started, a runtime's) is its message as it shows, matched against the
            // transcript; the headless assistant's is its whole reply so far.
            let agents = streamsAgentReplies(key)
            switch deltas.offer(key, text, now: .now) {
            case .draw(let t): chat(key).streamed(t, agents: agents, newest: newest)
            case .later(let wait):
                DispatchQueue.main.asyncAfter(deadline: .now() + wait) { [weak self] in
                    guard let self, let t = self.deltas.due(key, now: .now) else { return }
                    self.chat(key).streamed(t, agents: agents)
                }
            case .kept: break
            }
        case .interaction(let ix):
            receiveLiveInteraction(ix)
        case .interactionResolved(let id, let assistant):
            receiveInteractionResolved(id, assistant: assistant, group: group)
        case .interactionResolvedOccurrence(let id, let assistant, let createdAt):
            interactionResolvedOccurrence(id, assistant: assistant, createdAt: createdAt, group: group)
        case .interactionReanswered(let id, let answers):
            interactionStore.noteReanswer(group.isEmpty ? id : group + "|" + id, answers)
        case .toolCall(let callID, let name, let args, let autonomous):
            Task { await runPhoneTool(callID: callID, name: name, args: args, autonomous: autonomous, group: group) }
        case .hookEvent:
            break
        case .error(let key, let message):
            if let key {
                guard !isDeletedConversation(key) else { break }
                connection.caughtUp(Self.catchUpPart(key))
                let store = chat(key)
                #if DEBUG
                ChatTrace.shared.note(key, "hub error frame (items \(store.items.count), anchored \(store.anchored ? 1 : 0))")
                #endif
                if store.items.isEmpty || !store.anchored {
                    let failure = ItemsLoadErrorClassifier.classifyAPIError(status: 0, code: nil, message: message, rawMessage: message)
                    store.recordItemsLoadError(failure, historyNotFound: false)
                    if failure.retryable && isSubscribed(key) && itemsAutoRetryTasks[key] == nil {
                        itemsLoadGenerations[key, default: 0] &+= 1
                        let generation = itemsLoadGenerations[key, default: 0]
                        itemsRetryAttempts[key] = 0
                        scheduleItemsAutoRetry(key, generation: generation)
                    }
                } else if !APIError.isTimeoutText(message) {
                    store.error = message
                }
            } else if !APIError.isTimeoutText(message) {
                toast = Toast(message, style: .error)
            }
        }
    }

    /// A message's kind for `SDKOperations` (#40918): one of its closed set, `other` for the rest.
    static func landKind(_ ev: ServerEvent) -> String {
        switch ev {
        case .hello: "hello"
        case .counts: "counts"
        case .machines: "machines"
        case .sessions, .sessionsDelta, .sessionsList: "sessions"
        case .items: "items"
        case .live, .delta: "live"
        case .interaction, .interactionResolved, .interactionResolvedOccurrence, .interactionReanswered: "interaction"
        case .inbox: "inbox"
        case .todos: "todos"
        case .assistantFeed: "assistant_feed"
        case .taskPlan: "task_plan"
        default: "other"
        }
    }

    #if DEBUG || PERF_SIGNPOST
    static func perfName(_ ev: ServerEvent) -> String {
        switch ev {
        case .hello: "hello"
        case .counts: CountsViewMessage.messageType
        case .machines: "machines"
        case .sessions: "sessions"
        case .sessionsDelta: "sessions_delta"
        case .conversationDeleted: "conversation_deleted"
        case .sessionsList: "sessions_list"
        case .items: "items"
        case .screen: "screen"
        case .live: "live"
        case .delta: "delta"
        case .interaction: "interaction"
        case .interactionResolved, .interactionResolvedOccurrence: "interaction_resolved"
        case .interactionReanswered: "interaction_reanswered"
        case .toolCall: "tool_call"
        case .hookEvent: "hook"
        case .revs: "revs"
        case .lark: "lark"
        case .messaging: "messaging"
        case .agents: "agents"
        case .agentsPrefs: "agents.prefs"
        case .inbox: "inbox"
        case .todos: "todos"
        case .savedPrompts: "assistant_saved_prompts"
        case .messageReactions: MessageReactions.event
        case .starredMessages: "assistant_starred"
        case .assistantNotifications: "assistant_notifications"
        case .assistantWatches: "assistant_watches"
        case .pushGrading: "push_grading"
        case .conversationTopics: "conversation_topics"
        case .assistantSettings, .assistantSidebar: "assistant_settings"
        case .modelProfile: "model_profile"
        case .textLookupChanged: "text_lookup_changed"
        case .personas: "personas"
        case .look: "look"
        case .managers: "managers"
        case .directions: "directions"
        case .healthStrength: "health_strength"
        case .healthItems: "health_items"
        case .healthIntake: "health_intake"
        case .assistantPages: "assistant_pages"
        case .navigation: "navigation"
        case .uiPlacementsChanged: UIPlacementHello.invalidationType
        case .featuresChanged: UIPlacementHello.featuresChangedType
        case .assistantFeed: "assistant_feed"
        case .assistantView: "assistant_view"
        case .assistantViewAction: "assistant_view_action"
        case .assistantViewBlock: "assistant_view_block"
        case .assistantSurfaceStream: "assistant_surface_stream"
        case .taskPlan: "task_plan"
        case .fleet: "fleet"
        case .hubUpdate: "hub_update"
        case .readSettings: "read_settings"
        case .extensionOperation: "extension_operation"
        case .extensionAuth: "extension_auth"
        case .desktops: "desktops"
        case .terminal: "terminal"
        case .fsChanged: "fs_changed"
        case .pluginBadge: "plugin_ui"
        case .webBundleRevoked: "extensions.web_bundle_grant_revoked"
        case .extensionInvalidate: "extension_ui"
        case .meetingLive: "meeting_live"
        case .urgentCall: "urgent_call"
        case .sendReceipt(let receipt): receipt.key.kind == .todo ? SendReceipt.todoType : SendReceipt.messageType
        case .error: "error"
        }
    }
    #endif

    /// Haptic tick when a session we care about finishes while the user looks elsewhere.
    func notifyTransitions(old: [Session], new: [Session]) {
        let before = Dictionary(old.map { ($0.sessionID, $0.status) }, uniquingKeysWith: { a, _ in a })
        for s in new where before[s.sessionID] == .working && (s.status == .idle || s.status == .done) {
            if visibleSession == s.key { sawChat(s.key) }
            if visibleSession == s.key { Haptics.success() }
        }
    }

    // MARK: Phone tools

    /// autonomous: the hub's full-autonomy flag; `PhoneToolRegistry.call` checks it again and only then skips the card,
    /// so such a call never waits in `phoneConfirmations` behind another write's card.
    func runPhoneTool(callID: String, name: String, args: JSONValue, autonomous: Bool, group: String) async {
        #if DEBUG && (os(iOS) || os(visionOS))
        if name == RuntimeCLI.hubTool {
            let (text, isError) = await RuntimeCLI.runFromHub(args)
            toolResults.send(["type": "tool_result", "call_id": callID, "content": [["type": "text", "text": text]], "is_error": isError],
                             callID: callID, group: group, on: socket(group))
            return
        }
        #endif
        let (content, isError) = await PhoneToolRegistry.call(name: name, args: args, autonomous: autonomous,
            healthLoaded: { self.link(group)?.loadsHealth == true }) { [weak self] summary in
            await self?.confirm(summary) ?? false
        }
        guard let data = try? JSON.encoder.encode(content), let arr = try? JSONSerialization.jsonObject(with: data) else { return }
        // Allowed just as the app came back from the background, the socket may not be up yet: kept until it is (#4456).
        toolResults.send(["type": "tool_result", "call_id": callID, "content": arr, "is_error": isError], callID: callID, group: group,
                         on: socket(group))
    }


    func confirm(_ summary: String) async -> Bool {
        Haptics.attention()
        // One at a time: a second write waits behind the one on screen instead of taking its place (#4456).
        return await phoneConfirmations.ask(summary)
    }

    // MARK: Actions

    /// Unsent composer text per chat (also where an edited queued message lands); kept across launches.
    /// Backed by unobserved storage plus per-conversation `ComposerDraftState` cells so typing in one chat
    /// never triggers full-dictionary observation or full `draftMarks` scans (#32101).
    @ObservationIgnored var draftStorage: [SessionKey: String] = [:]
    @ObservationIgnored var draftCells: [SessionKey: ComposerDraftState] = [:]
    /// Keys written in memory before the async boot draft read lands, so disk state never overwrites early typing.
    @ObservationIgnored var bootDraftsLoaded = false
    @ObservationIgnored var pendingBootDraftsSave = false
    @ObservationIgnored var pendingBootContextsSave = false
    @ObservationIgnored var pendingBootCommentsSave = false
    @ObservationIgnored var mergingBootDrafts = false
    @ObservationIgnored var bootResetAllDrafts = false
    @ObservationIgnored var bootDraftsTouched: Set<SessionKey> = []
    @ObservationIgnored var bootContextsTouched: Set<SessionKey> = []
    @ObservationIgnored var bootCommentsTouched: Set<SessionKey> = []
    @ObservationIgnored var bootClearedGroups: Set<String> = []
    #if DEBUG
    @ObservationIgnored var fullDraftMarkScans = 0
    @ObservationIgnored var onBootDraftsDiskReadForTests: (@Sendable (Bool) -> Void)?
    #endif
    // MARK: Style

    /// How the app is drawn (Settings › Interface Style); RootView rebuilds everything when it changes.
    var style: AppStyle {
        get { appearance.style }
        set { appearance.style = newValue }
    }

    /// The app's colors (Settings › Appearance › Theme Color): the style's own, the persona's, or a fixed one; rebuilds everything too.
    var themeColor: ThemeColor {
        get { appearance.themeColor }
        set { appearance.themeColor = newValue }
    }

    /// Where Settings is (its pages), here and not in SettingsView's state: picking a style or a persona in Settings › Appearance
    /// rebuilds the whole tree (`look`), and the rebuilt settings stay on that page.
    var settingsPath = NavigationPath() {
        didSet {
            // A retained legacy top-level route still opens under Connectors, with a real parent for Back.
            if settingsPath == NavigationPath([SettingsPage.sent]) { settingsPath = SettingsPage.sentPath }
        }
    }

    /// Shared by native deep links and settings links supplied by channels.
    /// This iPhone's guided setup (`persona://iphone/setup`, #8199).
    func openIPhoneSetup() {
        settingsPath = SettingsPage.iphoneSetupPath
        selectedTab = .settings
        if tabRouter != nil { shellSettings = true }
    }

    func openSentRecords() {
        settingsPath = SettingsPage.sentPath
        selectedTab = .settings
        if tabRouter != nil { shellSettings = true }
    }

    /// A provider import link opened from outside (#5428): the Model providers page reads it through the hub's parse
    /// route and opens the wizard with the draft. Held only until the wizard takes it; never logged or shown, since it
    /// may carry a key.
    var providerImport: ProviderImportRequest?
    func openProviderImport(_ link: String) {
        let request = ProviderImportRequest(link: link)
        providerImport = request
        settingsPath.append(ModelLaunchersRoute(id: request.id))
        selectedTab = .settings
        if tabRouter != nil { shellSettings = true }
    }
    /// The space's other agent a chat page switched to in its header (`ChatView.switchTo`), by the session it opened
    /// with: the page built again for that path goes to it. Cleared back at the list.
    var chatSwitched: [SessionKey: SessionKey] = [:]

    /// The persona on screen: the chosen one, the built-in in Demo Mode (its packages are the user's hub's).
    var persona: Persona { isDemo ? .builtin : personas.current }

    /// What RootView keys the whole tree by: a new style, Theme Color or persona rebuilds it (tokens are static; a persona's
    /// palette is its own primary, and the colors under Match Avatar).
    var look: Look {
        appearance.look(persona: persona, extensionPalette: ExtensionThemesModel.shared.palette)
    }

    typealias Look = AppearanceStore.Look

    /// The accent the built-in persona is drawn in: the Theme Color as it is with no persona colors.
    var builtinAccent: Color { appearance.builtinAccent }

    /// The persona's palette into the spec (`StyleSpec.compose`), before RootView builds with it.
    func applyPersonaPalette() {
        appearance.applyPersonaPalette(persona.palette)
    }

    /// Agents (not the assistant) waiting on the user, not muted: the Agents tab's badge, the shell's Agents.
    var agentsWaiting: Int? { badges.agents }

    /// The shell's Settings sheet is up. Here and not in the shell's state: picking a style in it rebuilds the whole tree
    /// (`look`), and the rebuilt shell puts the sheet back on the same page (`settingsPath`).
    var shellSettings = false
    /// A shared template link waiting for Settings › Templates' native preview (#17129).
    var pendingNativeTemplate: String?
    /// A shared template link's own presentation, independent of the current conversation and shell (#17129).
    var templateLink: String?
    func openNativeTemplate(_ template: String) {
        templateLink = template
        pendingNativeTemplate = template
    }

    /// Add Computer / Confirm Computer over the whole app (AddComputerView.swift): set it from anywhere without a sheet of its own
    /// (`openAddComputer()`, `openConfirmComputer(_:)`, the main conversation's readiness card); nil closes it.
    var addComputer: AddComputerRequest?

    /// The home screen icon, the Avatar's (the system keeps it; this mirrors it and switches it, `followAppIcon`).
    var appIcon: AppIconModel { appearance.appIcon }

    /// Puts the Avatar's icon on the home screen, in the set for Light & Dark: when either changes and when the app comes to
    /// the front (a switch the system cut short, the first launch after the separate App Icon setting went). Nothing
    /// happens when it already is, so no alert.
    func followAppIcon() {
        appearance.followAppIcon(isDemo: isDemo, personaIcon: personas.appIcon)
    }

    /// Small / Standard / Large on top of the system's text size (Settings › Interface Style › Text Size); RootView applies it.
    var textSize: TextSize {
        get { appearance.textSize }
        set { appearance.textSize = newValue }
    }

    /// Match System / Light / Dark (Settings › Appearance › Light & Dark), on the app's windows; RootView puts it on a new window. Nothing is
    /// rebuilt (`look` stays): the tokens are dynamic colors and follow the window's style. The home screen icon, when
    /// it follows it (`AppIconChoice.followsScheme`: Mochi's Paper), switches to that look too.
    var colorScheme: ColorSchemeChoice {
        get { appearance.colorScheme }
        set { appearance.colorScheme = newValue }
    }

    // MARK: Snapshot

    /// Each group's default manager's Persona settings, kept for when its page shows again (`assistantConfig` is the page's
    /// of the moment).
    @ObservationIgnored var assistantByGroup: [String: APIClient.AssistantState] = [:]
    /// The groups whose default manager's settings were read in this run while another assistant was current
    /// (`refreshManagerRoster`): Health and the channels follow the default, whose own page didn't show.
    @ObservationIgnored var defaultAssistantReads: Set<String> = []

    /// Applies state loaded by `SnapshotStore` onto `AppModel`'s private backing stores during cold-start restoration.
    func applyRestoredSnapshot(_ restored: SnapshotStore.Restored) {
        for (group, roster) in restored.managerRosters where managerRosters[group] == nil {
            managerRosters[group] = roster
        }
        rostersKept.formUnion(restored.rostersKept)
        for (group, state) in restored.assistantByGroup {
            assistantByGroup[group] = state
        }
        for (key, state) in restored.assistantByManager {
            assistantByManager[key] = state
        }
        machines = restored.machines
        sessionsByMachine = Dictionary(grouping: restored.sessions.filter { $0.deleted != true }, by: \.machineRef)
        interactionStore.interactionSourceObservedAt = [:]
        interactionStore.interactions = Dictionary(restored.interactions.map { ($0.uid, $0) }, uniquingKeysWith: { a, _ in a })
        assistantConfig = heldAssistant(hub?.group ?? "")
        _ = keepingUndeletedConversations(restored.sessions)
        #if os(iOS)
        if usesPhoneChats { phoneChats.resume(phoneChatScope, in: self) }
        #endif
        followedScope = assistantScope // what was just restored was worked out for it
    }

    /// What the app holds about groups that are no longer there.
    func forgetGroups(_ gone: Set<String>, keepingPushKeys: Bool = false) {
        guard !gone.isEmpty else { return }
        var affected: [String: String] = [:]
        for key in chats.keys where gone.contains(key.group) {
            affected[key.sessionID] = affected[key.sessionID] ?? key.group
        }
        for (ref, rows) in sessionsByMachine where gone.contains(ref.group) {
            for row in rows { affected[row.sessionID] = affected[row.sessionID] ?? ref.group }
        }
        for feed in TasksStore.shared.feedConversations(inGroups: gone) {
            affected[feed.conversation] = affected[feed.conversation] ?? feed.group
        }
        deletedConversations = deletedConversations.filter { !gone.contains($0.group) }
        forgetSeen(in: gone)
        updateHeldRetryReceipts { receipts in receipts.filter { !gone.contains($0.target.session.group) } }
        if !keepingPushKeys { LarkChatOutbox.forget(groups: gone) }
        toolResults.forget(groups: gone)
        PortForwarder.shared.close(groups: gone)
        machines = machines.filter { !gone.contains($0.group) }
        sessionsByMachine = sessionsByMachine.filter { !gone.contains($0.key.group) }
        interactionStore.interactions = interactionStore.interactions.filter { !gone.contains($0.value.group) }
        AgentSync.stopDiskPulls(in: gone)
        for key in Array(chats.keys) where gone.contains(key.group) {
            dropChat(key, keepingTimeline: hasRetainedReference(to: key.sessionID, outside: gone))
        }
        forgetCells(inGroups: gone)
        terminalStreams.forget(groups: gone)
        // Removing a group is cache invalidation, not user deletion: drop state without a permanent tombstone so a
        // reconnect, re-pair or session re-apply reopens these conversations. Shared sessions still held by another
        // group keep their feed and timeline.
        for (sessionID, group) in affected where !hasRetainedReference(to: sessionID, outside: gone) {
            TasksStore.shared.invalidateForGroupRemoval(conversation: sessionID, group: group)
        }
        TasksStore.shared.forgetGroupTombstones(gone)
        for group in gone { ChatCache.queueRemoval(group: group, in: stateFolder) }
        if !bootDraftsLoaded {
            bootClearedGroups.formUnion(gone)
            pendingBootDraftsSave = true
            pendingBootContextsSave = true
            pendingBootCommentsSave = true
        }
        drafts = drafts.filter { !gone.contains($0.key.group) }
        composerContexts = composerContexts.filter { !gone.contains($0.key.group) }
        composerComments = composerComments.filter { !gone.contains($0.key.group) }
        heldAttachments = heldAttachments.filter { !gone.contains($0.key.group) }
        healthReports = healthReports.filter { !gone.contains($0.key) }
        TodosV1.shared.forget(gone)
        TodoOutbox.forgetHubs(gone) // the To-dos list's writes on those hubs: never sent, and off the disk
        #if os(iOS)
        LarkMeetingJoinModel.shared.forget(groups: gone, in: stateFolder)
        HealthBackgroundEligibility.shared.forgetGroups(gone)
        HealthOfflineCacheSync.shared.forgetGroups(gone)
        HealthSummaryObserver.shared.sync()
        HealthSampleWatcher.shared.start()
        workoutReports.forgetGroups(gone, model: self)
        keptTodos.forget(groups: gone)
        #endif
        if let k = openChat, gone.contains(k.group) { openChat = nil }
        if let k = assistantCurrent, gone.contains(k.group) { assistantCurrent = nil }
        for g in gone {
            link(g)?.stopHealthRelay(notifyHub: false, forgetConsent: true)
            StateCache.remove(Self.snapshotName(g), in: stateFolder)
            PinsStore.forget(suffix: g)
            AgentsDisplayStore.forget(group: g, in: stateFolder)
            assistantPicks[g] = nil
            managerRosters[g] = nil
            rostersKept.remove(g)
            managerRosterUnsupported.remove(g)
            inboxNeedsYou[g] = nil
            defaultAssistantReads.remove(g)
            assistantItemManagers = assistantItemManagers.filter { $0.key.group != g }
            InboxHandOffMemory.forget(group: g)
            ForwardMemory.forget(group: g)
            if !keepingPushKeys { PushCrypto.removeKey(group: g) }
        }
        if links.contains(where: { $0.fleet != nil }) { LiveActivityController.shared.apply(mergedFleet()) }
        saveOutbox()
    }
    @ObservationIgnored var appliedQuiet = QuietTasks()

    // MARK: Attachments

    /// Images handed to a chat's composer from elsewhere (an image edited in the viewer); the composer takes them.
    var composerInbox: [SessionKey: [UIImage]] = [:]
    /// Page excerpts picked as context for a chat's next message (`<persona-context>`).
    /// Kept across launches with the text (#4578): a quote is the larger part of a reply.
    var composerContexts: [SessionKey: [ContextRef]] = [:] {
        didSet {
            guard !mergingBootDrafts else { return }
            if !bootDraftsLoaded { bootContextsTouched.formUnion(composerContexts.keys); bootContextsTouched.formUnion(oldValue.keys) }
            saveContexts()
            markDrafts()
        }
    }
    @ObservationIgnored let contextWriter = Debouncer()
    /// Comments waiting to lead a chat's next message as `> ` blocks (code, a page's element, picked words;
    /// `MessageComments`, #151), kept across launches as the quotes are.
    var composerComments: [SessionKey: [MessageComment]] = [:] {
        didSet {
            guard !mergingBootDrafts else { return }
            if !bootDraftsLoaded { bootCommentsTouched.formUnion(composerComments.keys); bootCommentsTouched.formUnion(oldValue.keys) }
            saveComments()
            markDrafts()
        }
    }
    @ObservationIgnored let commentWriter = Debouncer()
    /// The chats with something unsent (text or quotes): the Agents rows' Draft (#4578). Apart from `drafts`, which
    /// changes on every key: this changes only when a chat gains or loses a draft, so the rows do not draw again as
    /// one is typed.
    var draftMarks: Set<SessionKey> = []
    /// A chat asked for its composer's keyboard (a message just quoted, #1058); the composer takes it and clears it.
    var composerFocus: SessionKey?

    func show(_ error: Error) {
        if error.isOffline { notDone(); return }
        if (error as? APIError)?.code == DemoText.code { toast = Toast(DemoText.notSent); return } // Demo Mode: not an error
        // Protocol admission refusals (HTTP 409 app_too_old / hub_too_old) already surface through the persistent
        // connection title, HubNoticeRow, and HubSettingsPage banner; suppress overlapping red error toasts.
        if (error as? APIError)?.hubCompat != nil { return }
        // A start or a send the hub refused with a code (no computer, Claude Code missing…): a card with what to do where
        // the conversation is, not a toast; a 409 is never quiet (docs/assistant/onboarding.md 5.2).
        if let coded = CodedFailure(error) {
            readiness.failure = coded
            readinessChanged()
            Haptics.error()
            return
        }
        guard !error.isQuiet else { return } // leaving a screen cancels its loads, a timeout gets retried: not shown
        toast = Toast(error.localizedDescription, style: .error)
        Haptics.error()
    }

    @ObservationIgnored var lastNotDone = Date.distantPast

    /// Something the user did needed the hub while it is out of reach: one calm line, at most every few seconds (the
    /// title already says why), instead of a red error per tap.
    func notDone() {
        guard Date.now.timeIntervalSince(lastNotDone) > 4 else { return }
        lastNotDone = .now
        toast = Toast(connection.networkUp ? String(localized: "Can't reach the hub. That action didn't go through.") : String(localized: "No network. That action didn't go through."), style: .info)
        Haptics.attention()
    }

    /// What the watch's summary and the Home Screen widgets show may have changed: the watch gets the summary, and
    /// the widgets' snapshot is written soon, coalesced (`HomeWidgetWriter`, docs/apple/home-widgets.md).
    func summariesChanged() {
        TodoStore.appInteractionsChanged()
        WatchSync.shared.push(summary: watchSummary())
        #if os(iOS)
        HomeWidgetWriter.shared.schedule()
        #endif
    }

    func watchSummary() -> WatchSummary {
        // A quiet task's agent and its questions are the main conversation's (#1731).
        let (live, asking) = QuietTasks.leavingOut(sessions: allSessions.filter { $0.status.isLive },
                                                   interactions: aggregatePendingInteractions, quiet: isQuiet)
        // Connectors' items too: the watch lists them read-only under their own label (#2727).
        let inbox = InboxStore.shared.items.filter { !$0.isDone && $0.triage == .action }
        // A task's agent asking: the watch names the task (docs/assistant/unified-entry.md「Steps」). Muted agents and spaces
        // stay off the wrist too (#4360), the same rule as the Agents badge and the inbox.
        let tasks = TasksStore.shared
        let interactions = asking.filter { $0.showsOnWatch && !isQuiet($0.sessionKey) && !isMuted($0.sessionKey) }.map { ix in
            var ix = ix
            ix.taskTitle = tasks.task(of: ix.sessionKey)?.title
            return ix
        }
        return WatchSummary(sessions: WatchGroupRefresh.summarySessions(live), interactions: interactions, machines: machines,
                            inbox: Array(inbox.prefix(20)), sideFold: links.isEmpty ? nil : sideFoldGroups.sorted())
    }

    // MARK: Extracted domain stored state

    // State backing AppModel+AssistantDomain.swift
    @ObservationIgnored var warmed: (launcher: String?, manager: String?, at: Date)?
    /// What the main conversation still needs (`AssistantReadinessModel`): the cards over the composer, the send button.
    let readiness = AssistantReadinessModel()
    /// The tab badges are published only when their numbers or availability change.
    var badges = TabBadges()
    @ObservationIgnored var watchingMutes = false
    // State backing AppModel+ChatSubscriptions.swift
    /// Routes a notification / deep link to the right tab; `latestAnswer` lands on the start of the agent's last answer.
    /// A child whose parent row is already in hand opens that parent, with the child's card revealed. Anything else
    /// opens immediately. A child whose row is not loaded yet is looked up in the background (`refreshSessionDetail`),
    /// and moves to the parent only when that parent row exists.
    /// Serial owner for running terminal Agent engine switches (`PersonaAgentSwitch`, #23393).
    @ObservationIgnored let agentSwitch = AgentSwitchStore()
    /// Per-session generation and bounded retry tracking for `GET /items` recovery (#22336).
    @ObservationIgnored var itemsLoadGenerations: [SessionKey: Int] = [:]
    @ObservationIgnored var itemsAutoRetryTasks: [SessionKey: (id: UUID, task: Task<Void, Never>)] = [:]
    @ObservationIgnored var itemsRetryAttempts: [SessionKey: Int] = [:]
    /// Test override for retry backoff durations (`ItemsAutoRetryPolicy.delaysSeconds` in production).
    @ObservationIgnored var itemsRetryDelaysForTests: [TimeInterval]? = nil
    @ObservationIgnored var unfolding: [String: Task<[Item], Error>] = [:]
    @ObservationIgnored var backgroundFoldTasks: [String: Task<ExpandedBackgroundFold, Error>] = [:]
    // State backing AppModel+ComposerAndDelivery.swift
    /// What each chat's composer holds besides its text (#2626): photos, videos and file uploads, in memory, as the
    /// text is in `drafts`. A composer built again keeps them: the whole tree is built again when iOS takes the app's
    /// snapshots in another width on its way to the background (iPhone Duo open, `RootView.usesShell`), and the photos
    /// picked were gone on the way back.
    @ObservationIgnored var heldAttachments: [SessionKey: ComposerAttachments] = [:]
    /// The new conversation's composer per hub group and page ("" the shown assistant's, `Session.healthSpace` Health's): its
    /// text, quotes and attachments, kept as a chat's are (#2626). Another hub's page starts empty: its files and
    /// quotes would name the other hub's machines and sessions.
    @ObservationIgnored var starterDrafts: [String: StarterDraft] = [:]
    /// Health's checkup reports on their way up, per hub group (#2836): the page is built again with the whole tree when
    /// iPhone Duo folds or opens, and the uploads under way lost their place in it.
    @ObservationIgnored var healthReports: [String: FileUploads] = [:]
    @ObservationIgnored let draftWriter = Debouncer()
    /// A send the computer refused because its input box holds a draft (SendSafety.swift).
    var sendRefusal: SendRefusal?
    /// Conversations with a `POST …/relays/deliver` request currently in flight (per-conversation double-submit guard).
    var deliveringRelays: Set<SessionKey> = []
    /// Session waiting for owner confirmation to stop running background tasks and send queued messages now (409
    /// `reason == "background_tasks"`, aligned with Web `queue-send-now.ts`).
    var pendingBackgroundSendNow: SessionKey?
    /// Launcher chosen in an assistant chat for its next messages (model switch).
    var assistantLaunchers: [SessionKey: String] = [:]
    /// The model picked for the next message here, with assistantLaunchers (nil: the launcher's default).
    var assistantModels: [SessionKey: String] = [:]
    /// Keep the operation through a lost reply, including when the caller supplied the ID.
    @ObservationIgnored var directSendRetries: [DirectSendRetryKey: DirectSend] = [:]
    /// Bumped whenever local seen marks change so paged Unread counts update immediately (#13524).
    var seenRevision: UInt64 = 0
    // State backing AppModel+SessionActions.swift
    /// An effort request has not answered yet. Follow-ups typed now wait in the same outbox as those typed once
    /// the node has accepted the change.
    @ObservationIgnored var effortRequests: [SessionKey: String] = [:]
    /// Speed requests in flight, shared by every rendering of a chat's native menu. The menu closes on a pick, so this
    /// cannot live in the view: reopening must show why the choices wait and must not issue the request twice.
    var serviceTierChanges: Set<SessionKey> = []
    /// What this device asked of a session's ultracode switch (`Ultracode.Ask`), until the session moved past it.
    var ultracodeAsks: [SessionKey: Ultracode.Ask] = [:]
    var terminalCloseOffers: [SessionKey: TerminalCloseOffer] = [:]
    /// Delete Chat (issue #1749): the hub takes it out of every app's list (the transcript stays on its computer, and it
    /// is listed again once used). It leaves this app's list right away; the hub's next sessions push agrees.
    /// The conversation last deleted from this app: every chat showing it closes (the split's detail, a Mac window),
    /// wherever the delete was asked from.
    var deletedSession: SessionKey?
    /// Moves on every change to the launchers (hide, restore, delete, save): Settings › Model Providers' list reloads on it, as
    /// the page a change is made on is not the list (#1433).
    var launchersRevision = 0
    @ObservationIgnored var removingMachines: Set<MachineRef> = []
    @ObservationIgnored var machineRemovalRevision: [String: Int] = [:]
    @ObservationIgnored var namingAgents: Set<SessionKey> = []
    @ObservationIgnored var deletingConversations: Set<SessionKey> = []
}

extension AppModel {
    /// All-day recording (docs/assistant/day-recap.md「Phone to hub」): whether the hub-level hub takes day recordings,
    /// from each of its hellos (an empty feature list included: a manager that lost the flag says so). Cached for launches
    /// in the background, told to the watch (`recordingDayHub`, with the consent and `recordingDayKeepDays`), and the
    /// upload tries a day an older manager or a refusal stopped once more.
    func learnedRecordingDay(_ hello: HubHello) {
        let offered = RecordingModule.allowance.offersWrites && hello.features.contains(RecordingDayContract.feature)
        let changed = RecordingDayDefaults.offered([]) != offered
        RecordingDayDefaults.remember(offered: offered)
        RecordingDayPhoneCapabilities.shared.hubChanged(offered: offered)
        // Every day's sync state reads the flag.
        if changed { RecordingDaySummaries.shared.refreshAll() }
        RecordingDaySync.shared.helloReceived(offered: offered)
        RecordingDayAudioSync.shared.helloReceived()
    }
    func protectedSessionKeys() -> Set<SessionKey> {
        var keys = Set<SessionKey>()
        if let openChat { keys.insert(openChat) }
        if let visibleSession { keys.insert(visibleSession) }
        if let currentStore { keys.insert(currentStore) }
        if let main = assistantMain { keys.insert(main) }
        keys.formUnion(subscribers.keys)
        for entry in shown { keys.insert(entry.key) }
        keys.formUnion(chats.keys)
        keys.formUnion(interactionStore.activeSessionKeys)
        return keys
    }
}
