package persona.feature.assistant

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.SidebarNavigationStore
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.*

/**
 * Which sidebar row stays shaded for the page root beside the column (#9667).
 * iOS `UnifiedSidebar.shownPlace` (UnifiedSidebar.swift:39–44); [None] has no place row.
 */
object AssistantSidebarShade {
    const val Conversation = "conversation"
    const val Overview = "overview"
    const val Starred = "starred"
    const val Inbox = "inbox"
    const val Messages = "messages"
    const val Todos = "todos"
    const val Tasks = "tasks"
    const val PersonalTodos = "personal-todos"
    const val Knowledge = "knowledge"
    const val Machines = "machines"
    const val Terminal = "terminal"
    const val Published = "published"
    const val Schedule = "schedule"
    const val Health = "health"
    const val None = "none"
    /** The new space form (#13500): [space] of [SpacesModel.NEW], a word no space's address may be. */
    const val NewSpace = "space:new"

    fun agent(key: SessionKey) = "agent:${key.path}"
    /** A domain space's row (#13500). */
    fun space(slug: String) = "space:$slug"
}

/** Split sidebar navigation for Tasks Kernel: Core Tasks and optional Personal To-dos. */
data class SidebarTasksSplit(
    val onCoreTasks: (() -> Unit)? = null,
    val onPersonalTodos: (() -> Unit)? = null,
)

/** The Agents list supplies the scroll viewport and places the footer below its Needs You jump. */
class MergedSidebarContent(
    val list: @Composable (LazyListState, LazyListScope.() -> Unit, @Composable () -> Unit, () -> Unit) -> Unit,
    val usage: @Composable () -> Unit,
    val agents: List<Session>,
    val agentMachines: Map<String, String>,
    val pinnedAgents: Set<String>,
    val onSearchAgent: (SessionKey) -> Unit,
    val agentsInFront: Boolean,
    val showKnowledge: Boolean,
    val herdrTabNameHubs: Set<String?> = emptySet(),
    val searchAgentSessions: (suspend (query: String, limit: Int) -> persona.core.contracts.api.AgentSearchResult?)? = null,
    val onSearchAgentSession: ((Session) -> Unit)? = null,
)

/** Stable latest-value holders for archive callbacks that outlive the click-time composition (#33698 P1-1). */
private class SidebarArchiveLatest(
    val active: State<SessionKey?>,
    val main: State<SessionKey?>,
    val previewedSnapshot: State<AssistantSnapshot>,
    val words: State<ConversationWords>,
    val conversationTreeEnabled: State<Boolean>,
    val conversationInFront: State<Boolean>,
    val onOpen: State<(SessionKey) -> Unit>,
    val onAction: State<(AssistantSidebarAction) -> Unit>,
)

@Composable
private fun rememberSidebarArchiveLatest(
    active: SessionKey?,
    mainSession: SessionKey?,
    previewedSnapshot: AssistantSnapshot,
    words: ConversationWords,
    conversationTreeEnabled: Boolean,
    conversationInFront: Boolean,
    onOpen: (SessionKey) -> Unit,
    onAction: (AssistantSidebarAction) -> Unit,
): SidebarArchiveLatest = SidebarArchiveLatest(
    active = rememberUpdatedState(active),
    main = rememberUpdatedState(mainSession),
    previewedSnapshot = rememberUpdatedState(previewedSnapshot),
    words = rememberUpdatedState(words),
    conversationTreeEnabled = rememberUpdatedState(conversationTreeEnabled),
    conversationInFront = rememberUpdatedState(conversationInFront),
    onOpen = rememberUpdatedState(onOpen),
    onAction = rememberUpdatedState(onAction),
)

/** The real shared history remains available even while a secondary page hides the Assistant root. */
@Composable
fun AssistantSidebarContent(
    snapshot: AssistantSnapshot,
    repository: AssistantRepository,
    active: SessionKey?,
    operationScope: CoroutineScope,
    demo: Boolean,
    onOpen: (SessionKey) -> Unit,
    onAction: (AssistantSidebarAction) -> Unit,
    onSettings: () -> Unit,
    onInbox: () -> Unit,
    onKnowledge: () -> Unit,
    onTodos: (() -> Unit)?,
    todoCount: Int,
    showTodos: Boolean,
    inboxCount: Int,
    settingsCount: Int,
    settingsDot: Boolean,
    settingsBadge: String?,
    pages: List<NavItem>,
    onPage: (String) -> Unit,
    onRetired: (SessionKey) -> Unit,
    /** A to-do's card / an Agent's session, from the Directions tree (#4352); null: those rows only fold. */
    onOpenTodo: ((String) -> Unit)? = null,
    onOpenAgent: ((SessionKey) -> Unit)? = null,
    switcher: AssistantSwitcherSlot? = null,
    /**
     * A regular window (open foldable / tablet): Search opens over the whole window as the open iPhone Duo (#9171).
     * Compact windows keep the drawer's inline search.
     */
    fullWindowSearch: Boolean = false,
    /**
     * Which row stays shaded for the visible root, including while drilled in and for an Agent on either tab
     * (iOS `UnifiedSidebar.shownPlace`, UnifiedSidebar.swift:39–44).
     * Null keeps the compact Persona drawer's conversation shading.
     */
    shadedPlace: String? = null,
    /** When the sidebar is a column beside the page, folds the column from its own header; null in a drawer or overlay. */
    onFoldColumn: (() -> Unit)? = null,
    merged: MergedSidebarContent? = null,
    onSchedule: (() -> Unit)? = null,
    /**
     * The selected hub group's management, scoped to the shown manager here. The shell draws this sidebar outside
     * `AssistantAppHost`, so [LocalAssistantHost] is null there; without this the conversation menu keeps only the two
     * copy actions (#17123). Null: the composition local, as an assistant-hosted page has it.
     */
    management: AssistantManagement? = LocalAssistantHost.current?.management,
    /** Hub-synced sidebar page arrangement (`/api/v1/navigation`); null falls back to [sidebarPrefs]. */
    sidebarNavigation: SidebarNavigationStore? = null,
    /** Explicit sidebar arrangement for previews/tests when [sidebarNavigation] is not attached. */
    sidebarPrefs: SidebarPrefs = SidebarPrefs.Empty,
    /** Explicit opt-in sidebar page keys (built-in and extension) for previews/tests when [sidebarNavigation] is not attached. */
    sidebarEnabled: List<String> = emptyList(),
    onOverview: (() -> Unit)? = null,
    overviewCount: Int = 0,
    overviewDot: Boolean = false,
    tasksSplit: SidebarTasksSplit? = null,
    onHomeTerminal: (() -> Unit)? = null,
    onPublishedPages: (() -> Unit)? = null,
    pendingRequests: List<persona.core.contracts.Interaction> = emptyList(),
    hubConnected: Boolean = true,
) {
    val choice by AssistantManagerChoice.current.collectAsStateWithLifecycle()
    val received = snapshot.takeIf { it.managerId == choice.shown }
        ?: AssistantSnapshot(manager = choice.manager, managerId = choice.shown)
    val base = management ?: LocalAssistantHost.current?.management
    val management = remember(base, choice.hubId, choice.shown) { base?.forManager(choice.shown) }
    // The domain spaces (#13500): the page opens them, so they show only where the page is the real assistant's.
    val sidebarHost = LocalAssistantSidebarHost.current
    val spacesEnabled = LocalSpaceConversationsEnabled.current?.collectAsStateWithLifecycle()?.value == true
    val spaces = rememberSpaces(choice.hubId, base,
        enabled = spacesEnabled && !demo && sidebarHost != null && repository is persona.core.contracts.api.AssistantConversations)
    val conversationArranger = remember(management, repository, demo) {
        management?.takeUnless { demo }?.let { api ->
            ConversationArranger(
                prepare = { repository.conversationOrderUpdater() },
                write = { order ->
                    api.updateConfig(AssistantConfigUpdate(conversationOrder = order)).conversationOrder
                },
            )
        }
    }
    val conversationArrangeUi = conversationArranger?.ui?.collectAsStateWithLifecycle()?.value ?: ConversationArrangeUi()
    val resources = LocalResources.current
    val copy = rememberCopy()
    val feedback = LocalAppFeedback.current
    val toast = rememberToastState()
    val haptics = persona.core.designsystem.rememberHaptics()
    val archivedWords = stringResource(R.string.assistant_archived)
    val words = conversationWords()
    var query by rememberSaveable(choice.hubId, choice.shown) { mutableStateOf("") }
    var fullSearchOpen by rememberSaveable(choice.hubId, choice.shown) { mutableStateOf(false) }
    var searchAgentsFirst by rememberSaveable(choice.hubId, choice.shown) { mutableStateOf(false) }
    fun openSearch(agentsFirst: Boolean) {
        searchAgentsFirst = agentsFirst
        fullSearchOpen = true
    }
    LaunchedEffect(fullWindowSearch) {
        if (fullWindowSearch) query = "" else fullSearchOpen = false
    }
    var ended by remember(management) { mutableStateOf(emptySet<SessionKey>()) }
    // Rename… and Archived (N) (iOS `AssistantSidebar`): titles given here and the archived conversations.
    val history = rememberConversationHistory(management?.takeUnless { demo }, repository)
    val archived = history.archiving
    val deleteSupported = management != null && !demo && ConversationDeleteFeature in LocalHubFeatures.current
    val openKeys = remember(received.conversations, history.deleted) {
        openKeys(received.conversations.filterNot { it.deleted || it.key in history.deleted })
    }
    var ending by remember { mutableStateOf<Pair<Session, AssistantManagement>?>(null) }
    var busy by remember { mutableStateOf(false) }
    var leaderArchiveConfirm by remember(management, demo) { mutableStateOf<Session?>(null) }
    var failure by remember { mutableStateOf<String?>(null) }
    fun failed(error: Exception) {
        failure = operationFeedback(error).text.resolve(resources)
        feedback?.failure(error)
    }
    val mutations = remember(management, demo, repository, operationScope, haptics, feedback, toast, resources) {
        AssistantConversationMutations(
            management = management?.takeUnless { demo },
            repository = repository,
            scope = operationScope,
            haptics = haptics,
            feedback = feedback,
            toast = toast,
            resources = resources,
            onFailure = { failure = operationFeedback(it).text.resolve(resources) },
        )
    }
    val foldContext = androidx.compose.ui.platform.LocalContext.current
    val foldStore = remember(foldContext) { SidebarFoldStore(foldContext) }
    val groupController = rememberSidebarConversationGroupController(
        management = management?.takeUnless { demo },
        repository = repository,
        scope = operationScope,
        resources = resources,
        haptics = haptics,
        feedback = feedback,
        toast = toast,
        onRenameFold = foldStore::renameTagGroupFold,
        onFailure = { failure = it },
    )
    // The visual projection performArchive's navigation order must match; declared before the function because the
    // async archive/undo callbacks read them.
    val orderedSnapshot = if (conversationArrangeUi.arranging || conversationArrangeUi.pending > 0) {
        received.copy(conversationOrder = conversationArrangeUi.order)
    } else received
    val previewedSnapshot = mutations.applyPreview(groupController.applyPreview(orderedSnapshot))
    val conversationTreeEnabled = sidebarConversationTreeEnabled()
    // The coordinator outlives the composition that started an archive (a late undo-failure callback can land seconds
    // later); read the current selection, projection and navigation callbacks through stable remembered state so those
    // callbacks never capture a stale parameter (#33698 P1-1). Bundled in one holder to keep the large composable
    // under the Compose remember budget.
    val archiveLatest = rememberSidebarArchiveLatest(
        active = active,
        mainSession = received.mainSession,
        previewedSnapshot = previewedSnapshot,
        words = words,
        conversationTreeEnabled = conversationTreeEnabled,
        conversationInFront = shadedPlace == null || shadedPlace == AssistantSidebarShade.Conversation,
        onOpen = onOpen,
        onAction = onAction,
    )
    val latestActive = archiveLatest.active
    val latestMain = archiveLatest.main
    val latestPreviewedSnapshot = archiveLatest.previewedSnapshot
    val latestWords = archiveLatest.words
    val latestConversationTreeEnabled = archiveLatest.conversationTreeEnabled
    val latestConversationInFront = archiveLatest.conversationInFront
    val latestOnOpen = archiveLatest.onOpen
    val latestOnAction = archiveLatest.onAction
    fun performArchive(session: Session) {
        if (management?.takeUnless { demo } == null) return
        if (session.key in history.archiving) return
        // One state machine and Undo path for the standalone sidebar and the page root (#33698).
        mutations.archive(
            session, archivedWords, resources.getString(R.string.assistant_archive_undo),
            ConversationArchiveCoordinator.Interaction(
                hide = { history.beginArchiving(session.key) },
                reveal = { history.rollbackArchiving(session.key) },
                commit = { history.commitArchiving(session.key, repository.assistant.value.conversations) },
                isActive = { latestConversationInFront.value && latestActive.value == session.key },
                moveAway = {
                    val liveSnapshot = latestPreviewedSnapshot.value
                    val mainKey = latestMain.value
                    val target = nextArchiveTargetKey(
                        archiveVisibleOrderKeys(
                            snapshot = liveSnapshot.copy(
                                conversations = history.tagged(liveSnapshot.conversations),
                            ),
                            words = latestWords.value,
                            archivedKey = session.key,
                            excludedKeys = history.archiving + history.deleted,
                            activeTag = history.activeTag,
                            conversationTreeEnabled = latestConversationTreeEnabled.value,
                        ),
                        session.key, mainKey,
                    )
                    if (target != null) latestOnOpen.value(target)
                    else latestOnAction.value(AssistantSidebarAction.MainConversation)
                    target ?: mainKey
                },
                moveBack = { latestOnOpen.value(session.key) },
                isShowing = { target ->
                    latestConversationInFront.value && latestActive.value == target
                },
            ),
        )
    }
    val groups = remember(conversationTreeEnabled, previewedSnapshot, query, ended, archived, history.deleted, words, history.titles, history.tagEdits, history.activeTag) {
        orthogonalConversationGroups(previewedSnapshot.copy(conversations = history.tagged(previewedSnapshot.conversations.filter {
            !it.deleted && it.key !in archived && it.key !in history.deleted
        }.map {
            if (it.key in ended) it.copy(status = "offline", state = "offline") else it
        })), query, words, activeTag = history.activeTag, conversationTreeEnabled = conversationTreeEnabled)
    }
    val latestArrangeActivityIds = rememberUpdatedState(groups.others.map { it.sessionId })
    val beginArrange: (() -> Unit)? = conversationArranger?.let { controller ->
        {
            query = ""
            fullSearchOpen = false
            history.activeTag?.let(history::selectTag)
            operationScope.launch {
                controller.start(if (conversationArrangeUi.pending > 0) conversationArrangeUi.order else received.conversationOrder)
            }
        }
    }
    LaunchedEffect(conversationArranger, resources, feedback) {
        val controller = conversationArranger ?: return@LaunchedEffect
        controller.events.collect { event ->
            when (event) {
                is ConversationArrangeEvent.Failed -> failed(event.error)
                is ConversationArrangeEvent.Reset -> {
                    val message = resources.getString(R.string.assistant_arrange_reset_done)
                    val undo = FeedbackAction(resources.getString(R.string.assistant_arrange_undo)) {
                        operationScope.launch { controller.undoReset(event.revision, latestArrangeActivityIds.value) }
                    }
                    if (feedback?.notice(message, undo) != true) toast.show(FeedbackNotice(message, undo))
                }
            }
        }
    }
    val searchOn = management != null && !demo && AssistantSearchFeature in LocalHubFeatures.current
    val openChats = remember(received.conversations, ended, archived, history.deleted, history.titles, history.tagEdits) {
        history.tagged(received.conversations.filter { !it.deleted && !it.archived && !it.isSideChat && it.key !in archived && it.key !in history.deleted }.map {
            if (it.key in ended) it.copy(status = "offline", state = "offline") else it
        })
    }
    val knownChats = remember(received.conversations, ended, archived, history.deleted, history.titles, history.tagEdits, history.archived, history.restoring) {
        val listed = received.conversations.filter { !it.deleted && !it.isSideChat && it.key !in archived && it.key !in history.deleted }.map {
            if (it.key in ended) it.copy(status = "offline", state = "offline") else it
        }
        history.tagged((listed + history.shownArchived(openKeys(openChats))).distinctBy { it.sessionId })
    }
    val tagChoices = remember(knownChats) { inUseConversationTags(knownChats) }
    val (foundChats, searchPartial) = rememberFoundChats(
        query, remember(groups) { (groups.directions + groups.pinned + groups.others).distinctBy { it.sessionId } },
        knownChats.withConversationTag(history.activeTag), searchOn, management, "${choice.hubId.orEmpty()}|${choice.shown}",
        activeTag = history.activeTag)
    val fullSearchChats = remember(openChats, groups.directions, groups.externalDirections) {
        openChats + groups.directions.filter { it.sessionId in groups.externalDirections }
    }
    Column(Modifier.fillMaxHeight()) {
        failure?.let { JNotice(it, status = Status.NeedsYou) }
        Box(Modifier.weight(1f)) {
            val visibleGroups = if (merged == null) groups else groups.copy(
                main = groups.main ?: openChats.firstOrNull { it.key == received.mainSession },
                others = if (conversationArrangeUi.arranging) groups.others
                    else groups.others.filterNot { chat -> groups.recent.any { it.key == chat.key } },
            )
            CompositionLocalProvider(LocalSidebarPublishedPagesAction provides onPublishedPages) {
            AssistantDrawer(query, { query = it }, visibleGroups, active = active, hasMain = received.mainSession != null,
                onEnd = management?.takeUnless { demo }?.let { target -> { session: Session -> ending = session to target } },
                onMain = { received.mainSession?.let(onOpen) ?: onAction(AssistantSidebarAction.MainConversation) },
                onOpen = onOpen,
                onInfo = { topic -> when (topic) {
                    AssistantInfo.Knowledge -> onKnowledge()
                    AssistantInfo.Schedule -> if (onSchedule != null) onSchedule() else onAction(AssistantSidebarAction.ScheduledTasks)
                    AssistantInfo.Session -> onAction(AssistantSidebarAction.SessionInfo)
                    AssistantInfo.Launcher, AssistantInfo.Settings -> onAction(AssistantSidebarAction.Launcher)
                } },
                onNew = { onAction(AssistantSidebarAction.NewConversation) },
                // The health space (docs/assistant/health.md, #41744): stays reachable even when module.health is off or
                // disconnected so historical Health chats and permanent read-only Health records remain accessible.
                onHealth = if (demo || (merged != null && repository !is persona.core.contracts.api.AssistantConversations)) null
                    else ({ onAction(AssistantSidebarAction.Health) }),
                onSettings = onSettings,
                onInbox = onInbox, inboxCount = inboxCount,
                onCopy = { copy(it.sessionId, resources.getString(R.string.assistant_copied_session_id)) },
                onArchive = if (management != null && !demo) ({ session: Session ->
                    if (session.key !in archived) {
                        if (isLeaderArchiveTarget(session, received)) leaderArchiveConfirm = session
                        else performArchive(session)
                    }
                }) else null,
                onDelete = if (deleteSupported) ({ session: Session -> history.requestDelete(session) }) else null,
                canDelete = { session ->
                    conversationDeleteAllowed(
                        session = session,
                        supported = deleteSupported,
                        main = previewedSnapshot.mainSession,
                        builtIn = previewedSnapshot.backgroundSupervisor,
                        pinned = isConversationPinnedForDelete(session, previewedSnapshot),
                        leader = isConversationLeaderForDelete(session, previewedSnapshot),
                        grouped = isConversationGroupedForDelete(session, previewedSnapshot),
                    )
                },
                onPin = if (management != null && !demo && received.conversationPinsSupported) ({ session: Session ->
                    mutations.togglePin(session, session.sessionId in groups.pinnedIds, received.conversationPins)
                }) else null,
                onRename = if (management != null && !demo) ({ session: Session -> history.renaming = session }) else null,
                onEditTags = if (management != null && !demo) ({ session: Session -> history.editingTags = session }) else null,
                onDiagnostics = { copy(conversationDiagnostics(it), resources.getString(R.string.assistant_diagnostics_copied)) },
                archivedCount = history.shownArchived(openKeys).size, onArchived = { history.archivedOpen = true },
                tagChoices = tagChoices, activeTag = history.activeTag, onTag = history::selectTag,
                tagFilterBar = if (management != null && !demo && received.conversationTagFilters.supported) ({
                    ConversationTagFilterBar(
                        entries = conversationTagFilterEntries(tagChoices, received.conversationTagFilters),
                        activeTag = history.activeTag,
                        customized = received.conversationTagFilters.customized,
                        editing = history.editingTagFilters,
                        busy = history.tagFiltersBusy,
                        onSelect = history::selectTag,
                        onChange = { next ->
                            val result = history.saveConversationTagFilters(next)
                            (result.exceptionOrNull() as? Exception)?.let(::failed)
                            result.isSuccess
                        },
                        onEdit = { history.editingTagFilters = true },
                        onDone = { history.editingTagFilters = false },
                    )
                }) else null,
                onTodos = onTodos, todoCount = todoCount, showTodos = showTodos,
                settingsCount = settingsCount, settingsDot = settingsDot, settingsBadge = settingsBadge,
                pages = pages, onPage = onPage, onOpenTodo = onOpenTodo, onOpenAgent = onOpenAgent, switcher = switcher,
                found = foundChats, searchPartial = searchPartial, pendingRequests = pendingRequests,
                fullWindowSearch = fullWindowSearch,
                onFullSearch = { if (fullWindowSearch) openSearch(merged?.agentsInFront == true) },
                shadedPlace = shadedPlace,
                onFoldColumn = onFoldColumn,
                merged = merged,
                showSchedule = merged == null || (management != null && !demo),
                onAgentSearch = { openSearch(true) },
                arranger = conversationArranger, arrangeScope = operationScope, onArrange = beginArrange,
                groupController = if (management != null && !demo) groupController else null,
                spaces = spaces?.sidebar,
                onSpace = { slug -> sidebarHost?.openSpace = slug; onAction(AssistantSidebarAction.Space) },
                onNewSpace = { sidebarHost?.openSpace = SpacesModel.NEW; onAction(AssistantSidebarAction.Space) },
                frontSpace = sidebarHost?.spaceInFront,
                navigation = sidebarNavigation?.state?.collectAsStateWithLifecycle()?.value ?: SidebarNavigationState(sidebarPrefs, sidebarEnabled = sidebarEnabled),
                onOverview = onOverview, overviewCount = overviewCount, overviewDot = overviewDot,
                tasksSplit = tasksSplit,
                onHomeTerminal = onHomeTerminal)
            }
            JToastHost(toast, Modifier.align(Alignment.TopCenter))
        }
    }
    if (fullSearchOpen && fullWindowSearch) {
        AssistantFullSearch(
            chats = fullSearchChats,
            known = knownChats,
            searchOn = searchOn,
            management = management,
            hubKey = "${choice.hubId.orEmpty()}|${choice.shown}",
            words = words,
            names = received.directionNames,
            externalDirections = groups.externalDirections,
            backgroundId = received.backgroundSupervisor,
            activeTag = history.activeTag,
            mainKey = received.mainSession,
            onOpen = { key ->
                fullSearchOpen = false
                onOpen(key)
            },
            onDismiss = { fullSearchOpen = false },
            agents = merged?.agents,
            agentMachines = merged?.agentMachines.orEmpty(),
            pinnedAgents = merged?.pinnedAgents.orEmpty(),
            herdrTabNameHubs = merged?.herdrTabNameHubs.orEmpty(),
            agentsFirst = searchAgentsFirst,
            onOpenAgent = if (merged == null && onOpenAgent == null) null else ({ key ->
                fullSearchOpen = false
                if (merged != null) merged.onSearchAgent(key) else onOpenAgent?.invoke(key)
            }),
            agentSearch = merged?.searchAgentSessions,
            onOpenAgentSession = merged?.onSearchAgentSession?.let { open ->
                { session ->
                    fullSearchOpen = false
                    open(session)
                }
            },
        )
    }
    ConversationHistoryDialogs(history, previewedSnapshot.conversations, operationScope, onOpen = onOpen,
        customizedTagFilters = previewedSnapshot.conversationTagFilters.customized,
        mainSession = previewedSnapshot.mainSession,
        builtInSupervisor = previewedSnapshot.backgroundSupervisor,
        pinnedIds = groups.pinnedIds,
        leaderIds = groups.leaderIds,
        groupedIds = groups.groupedIds,
        deleteSupported = deleteSupported,
        onDeleted = onRetired,
        notice = { feedback?.notice(it, persona.core.designsystem.FeedbackStyle.Success) }, failure = ::failed)
    ending?.let { (session, target) ->
        EndConversationDialog(session, target, repository, operationScope, words, busy,
            onBusy = { busy = it },
            onEnded = { ended = ended + session.key; onRetired(session.key); ending = null },
            onDismiss = { if (!busy) ending = null }, onFailed = { failed(it) })
    }
    LeaderArchiveConfirmDialog(
        pending = leaderArchiveConfirm,
        snapshot = received,
        archiving = archived,
        words = words,
        enabled = management != null && !demo,
        active = active,
        scopeKey = management,
        drawerOpen = sidebarHost?.opened?.value,
        onDismiss = { leaderArchiveConfirm = null },
        onConfirm = { session ->
            if (leaderArchiveConfirm?.key == session.key) {
                leaderArchiveConfirm = null
                performArchive(session)
            }
        },
    )
}

/** Asks before [session] ends for good. The caller holds [busy] and keeps the dialog open while the hub answers. */
@Composable
private fun EndConversationDialog(
    session: Session,
    target: AssistantManagement,
    repository: AssistantRepository,
    operationScope: CoroutineScope,
    words: ConversationWords,
    busy: Boolean,
    onBusy: (Boolean) -> Unit,
    onEnded: () -> Unit,
    onDismiss: () -> Unit,
    onFailed: (Exception) -> Unit,
) {
    JDialog(onDismiss = onDismiss, title = stringResource(R.string.assistant_end_title),
        text = stringResource(R.string.assistant_end_text, session.conversationTitle(words)),
        destructive = true, confirmEnabled = !busy,
        confirm = stringResource(R.string.assistant_end) to {
            onBusy(true)
            operationScope.launch {
                try {
                    target.endConversation(session.key)
                    onEnded()
                    repository.refresh()
                } catch (cancelled: CancellationException) { throw cancelled }
                catch (error: Exception) { onFailed(error) }
                finally { onBusy(false) }
            }
        }, dismiss = stringResource(R.string.assistant_cancel) to onDismiss)
}
