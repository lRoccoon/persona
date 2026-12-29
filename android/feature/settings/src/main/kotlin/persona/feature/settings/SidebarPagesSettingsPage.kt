package persona.feature.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch
import persona.core.contracts.api.NavigationSyncStatus
import persona.core.contracts.api.SidebarNavigationStore
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SIDEBAR_GROUPS_MAX
import persona.core.contracts.api.SIDEBAR_GROUP_TITLE_MAX
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.api.canOmitSidebarPage
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JDialog
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JListPage
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSwitch
import persona.core.designsystem.JTextField
import persona.core.designsystem.JToastHost
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rememberToastState
import persona.core.domain.navigation.SIDEBAR_EXTENSION_CAP
import persona.core.domain.navigation.SIDEBAR_SETTINGS_PAGE
import persona.core.domain.navigation.arrangeSidebarSections
import persona.core.domain.navigation.inSidebarList
import persona.core.domain.navigation.orderedSidebarPages
import persona.core.domain.navigation.sidebarDisplay
import persona.core.domain.navigation.sidebarPageGroups
import persona.core.domain.navigation.withSidebarGroupAdded
import persona.core.domain.navigation.withSidebarGroupMoved
import persona.core.domain.navigation.withSidebarGroupRemoved
import persona.core.domain.navigation.withSidebarGroupRenamed
import persona.core.domain.navigation.withSidebarPageGroup
import persona.core.domain.navigation.withSidebarPageMovedInGroup
import persona.core.domain.navigation.withSidebarPageShown

private sealed interface SidebarGroupDialog {
    data object Create : SidebarGroupDialog
    data class Rename(val group: SidebarPageGroup, val currentName: String) : SidebarGroupDialog
}

/**
 * Settings › Organize sidebar: reorder sidebar pages, move pages between the main list and More, manage custom and
 * extension groups, and reset to defaults, synced via `PUT /api/v1/navigation`.
 */
@Composable
internal fun SidebarPagesSettingsPage(
    store: SidebarNavigationStore?,
    availablePages: List<SidebarOrganizerPage>,
    onBack: () -> Unit,
) {
    if (store == null) {
        JListPage(title = stringResource(R.string.settings_sidebar_pages_title), onBack = onBack) {
            item("unavailable") {
                JEmptyState(
                    title = stringResource(R.string.settings_sidebar_pages_unavailable_title),
                    description = stringResource(R.string.settings_sidebar_pages_unavailable_detail),
                    icon = PersonaIcons.sidebar,
                )
            }
        }
        return
    }
    LaunchedEffect(store) { store.refresh() }
    val state by store.state.collectAsStateWithLifecycle()
    val prefs = state.prefs
    val readOnly = state.syncStatus == NavigationSyncStatus.ReadOnly
    val scope = rememberCoroutineScope()
    val resources = LocalResources.current
    val toast = rememberToastState()

    val settingsLabel = stringResource(R.string.settings_title)
    val defaultGroupTitle = stringResource(R.string.settings_sidebar_pages_default_group)
    val allPages = remember(availablePages, settingsLabel) {
        if (availablePages.any { it.key == SIDEBAR_SETTINGS_PAGE }) availablePages
        else availablePages + SidebarOrganizerPage(
            key = SIDEBAR_SETTINGS_PAGE,
            label = settingsLabel,
            icon = PersonaIcons.settings,
        )
    }
    val byKey = remember(allPages) { allPages.associateBy { it.key } }
    val orderedKeys = remember(allPages, prefs.order) { orderedSidebarPages(allPages.map { it.key }, prefs.order) }
    val orderedPages = remember(orderedKeys, byKey) { orderedKeys.mapNotNull { byKey[it] } }
    val display = remember(state) { state.sidebarDisplay() }
    val listed = remember(orderedPages, display.prefs) { inSidebarList(orderedPages, display.prefs, { it.key }, { it.group }) }
    val groups = remember(allPages, prefs) { sidebarPageGroups(allPages, prefs) { it.group } }
    val groupIds = remember(groups) { groups.map { it.id } }
    val visibility = rememberSidebarVisibility(store, state, allPages, toast)
    val visibilityChanged = state.sidebarEnabled.isNotEmpty() || state.sidebarOmitted.isNotEmpty() ||
        state.legacySidebar && state.locallyHidden.isNotEmpty()
    val arranged = remember(allPages, prefs, orderedKeys, display) {
        // Show every currently visible page (main list or More) inside its assigned group in user order, matching Web.
        arrangeSidebarSections(
            pages = allPages,
            prefs = prefs.copy(hidden = emptyList(), shown = orderedKeys),
            keyOf = { it.key },
            groupOf = { it.group },
            sidebarOmitted = display.omitted,
            sidebarEnabled = display.enabled,
            legacySidebar = display.legacySidebar,
        )
    }

    var groupDialog by remember { mutableStateOf<SidebarGroupDialog?>(null) }
    var pickingGroupFor by remember { mutableStateOf<SidebarOrganizerPage?>(null) }

    fun applyPrefs(next: SidebarPrefs) {
        scope.launch { store.update(next) }
    }

    fun groupLabel(group: SidebarPageGroup): String = group.title?.takeIf { it.isNotBlank() } ?: defaultGroupTitle

    Box(Modifier.fillMaxSize()) {
        JListPage(
            title = stringResource(R.string.settings_sidebar_pages_title),
            onBack = onBack,
            actions = {
                val restore: () -> Unit = {
                    scope.launch {
                        val visibilityReset = if (visibilityChanged) {
                            store.resetVisibility()
                        } else true
                        val pagesReset = if (prefs.isChosen) store.reset() else true
                        if (visibilityReset && pagesReset) {
                            toast.show(FeedbackNotice(resources.getString(R.string.settings_sidebar_pages_reset_done)))
                        }
                    }
                }
                if ((prefs.isChosen || visibilityChanged) && !readOnly) {
                    JButton(
                        text = stringResource(R.string.settings_sidebar_pages_reset),
                        onClick = restore,
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        modifier = Modifier.testTag("sidebar-organizer-reset"),
                    )
                }
            },
        ) {
            if (readOnly) {
                item("sidebar-readonly-notice") {
                    JNotice(
                        text = stringResource(R.string.settings_sidebar_pages_readonly_detail),
                        title = stringResource(R.string.settings_sidebar_pages_readonly_title),
                        status = Status.NeedsYou,
                        icon = PersonaIcons.info,
                        modifier = Modifier.testTag("sidebar-organizer-readonly"),
                    )
                }
            } else if (state.syncStatus == NavigationSyncStatus.Error) {
                item("sidebar-error-notice") {
                    JNotice(
                        text = stringResource(R.string.settings_sidebar_pages_sync_error),
                        status = Status.NeedsYou,
                        icon = PersonaIcons.info,
                        actionLabel = stringResource(R.string.settings_sidebar_pages_retry),
                        onAction = { applyPrefs(prefs) },
                        inlineAction = true,
                        modifier = Modifier.testTag("sidebar-organizer-error"),
                    )
                }
            }

            hiddenSidebarEntries(visibility)
            if (visibility.editable) item("sidebar-visibility-hint") {
                SettingsCaption(stringResource(R.string.settings_sidebar_visibility_hint), Modifier.padding(top = Tokens.Space.m))
            }
            arranged.sections.forEachIndexed { sectionIndex, section ->
                val group = groups.getOrElse(sectionIndex) { SidebarPageGroup(section.id, section.title) }
                val groupTitle = groupLabel(group)
                val groupKeys = section.pages.map { it.key }
                item("group-header-${section.id}") {
                    SidebarOrganizerGroupHeader(
                        title = groupTitle,
                        canMoveUp = !readOnly && sectionIndex > 0,
                        canMoveDown = !readOnly && sectionIndex < arranged.sections.lastIndex,
                        canRename = !readOnly,
                        canRemove = !readOnly && section.id.isNotEmpty(),
                        onMoveUp = { applyPrefs(prefs.withSidebarGroupMoved(groupIds, section.id, -1)) },
                        onMoveDown = { applyPrefs(prefs.withSidebarGroupMoved(groupIds, section.id, 1)) },
                        onRename = { groupDialog = SidebarGroupDialog.Rename(group, group.title.orEmpty()) },
                        onRemove = {
                            val previous = prefs
                            val next = prefs.withSidebarGroupRemoved(section.id)
                            scope.launch {
                                if (store.update(next)) {
                                    toast.show(
                                        FeedbackNotice(
                                            message = resources.getString(R.string.settings_sidebar_pages_group_removed, groupTitle),
                                            action = FeedbackAction(resources.getString(R.string.settings_sidebar_pages_undo)) {
                                                scope.launch { store.update(previous) }
                                            },
                                        ),
                                    )
                                }
                            }
                        },
                    )
                }
                if (section.pages.isEmpty()) {
                    item("group-empty-${section.id}") {
                        JGroupItem(GroupPosition.Single) {
                            Text(
                                text = stringResource(R.string.settings_sidebar_pages_group_empty),
                                style = PersonaTheme.type.caption,
                                color = PersonaTheme.palette.ink3,
                                modifier = Modifier.fillMaxWidth().padding(Tokens.Space.l),
                            )
                        }
                    }
                } else {
                    section.pages.forEachIndexed { pageIndex, page ->
                        item("page-${section.id}-${page.key}") {
                            JGroupItem(GroupPosition.of(pageIndex, section.pages.size)) {
                                SidebarOrganizerPageRow(
                                    page = page,
                                    visibility = visibility,
                                    shownInList = page.key in listed,
                                    readOnly = readOnly,
                                    canMoveUp = pageIndex > 0,
                                    canMoveDown = pageIndex < section.pages.lastIndex,
                                    canAssignGroup = groups.size > 1,
                                    onMoveUp = { applyPrefs(prefs.withSidebarPageMovedInGroup(orderedKeys, groupKeys, page.key, -1)) },
                                    onMoveDown = { applyPrefs(prefs.withSidebarPageMovedInGroup(orderedKeys, groupKeys, page.key, 1)) },
                                    onPickGroup = { pickingGroupFor = page },
                                    onToggleShown = { on -> applyPrefs(prefs.withSidebarPageShown(page.key, on)) },
                                )
                            }
                        }
                    }
                }
            }

            if (!readOnly && groups.size < SIDEBAR_GROUPS_MAX) {
                item("new-group") {
                    Box(Modifier.fillMaxWidth().padding(top = Tokens.Space.m)) {
                        JButton(
                            text = stringResource(R.string.settings_sidebar_pages_new_group),
                            onClick = { groupDialog = SidebarGroupDialog.Create },
                            kind = JButtonKind.Secondary,
                            size = JButtonSize.Medium,
                            icon = PersonaIcons.add,
                            modifier = Modifier.testTag("sidebar-organizer-new-group"),
                        )
                    }
                }
            }

            item("sidebar-footer") {
                Column(
                    Modifier.fillMaxWidth().padding(top = Tokens.Space.m),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    SettingsCaption(stringResource(R.string.settings_sidebar_pages_footer, SIDEBAR_EXTENSION_CAP))
                    val syncNote = when (state.syncStatus) {
                        NavigationSyncStatus.LocalOnly -> stringResource(R.string.settings_sidebar_pages_local_only)
                        NavigationSyncStatus.ReadOnly -> stringResource(R.string.settings_sidebar_pages_readonly_footer)
                        else -> stringResource(R.string.settings_sidebar_pages_synced_footer)
                    }
                    SettingsCaption(syncNote, Modifier.testTag("sidebar-organizer-sync-note"))
                }
            }
        }
        JToastHost(toast, Modifier.align(Alignment.TopCenter))
    }

    groupDialog?.let { dialog ->
        val isCreate = dialog is SidebarGroupDialog.Create
        val allowBlank = dialog is SidebarGroupDialog.Rename && !dialog.group.id.startsWith("u:")
        SidebarGroupNameDialog(
            title = stringResource(
                if (isCreate) R.string.settings_sidebar_pages_new_group_title
                else R.string.settings_sidebar_pages_rename_group_title,
            ),
            initialName = if (dialog is SidebarGroupDialog.Rename) dialog.currentName else "",
            allowBlank = allowBlank,
            helperText = if (allowBlank) stringResource(R.string.settings_sidebar_pages_rename_blank_hint) else null,
            onDismiss = { groupDialog = null },
            onSave = { name ->
                when (dialog) {
                    SidebarGroupDialog.Create -> {
                        prefs.withSidebarGroupAdded(groupIds, name)?.let { (next, _) -> applyPrefs(next) }
                    }
                    is SidebarGroupDialog.Rename -> {
                        applyPrefs(prefs.withSidebarGroupRenamed(groupIds, dialog.group.id, name))
                    }
                }
                groupDialog = null
            },
        )
    }

    pickingGroupFor?.let { targetPage ->
        val currentGroupId = arranged.sections.firstOrNull { s -> s.pages.any { it.key == targetPage.key } }?.id.orEmpty()
        JActionSheet(
            title = stringResource(R.string.settings_sidebar_pages_move_to_group_title, targetPage.label),
            actions = groups.map { g ->
                JAction(
                    label = groupLabel(g),
                    icon = PersonaIcons.folder,
                    checked = g.id == currentGroupId,
                    onClick = { applyPrefs(prefs.withSidebarPageGroup(targetPage.key, g.id)) },
                )
            },
            onDismiss = { pickingGroupFor = null },
        )
    }
}

@Composable
private fun SidebarOrganizerGroupHeader(
    title: String,
    canMoveUp: Boolean,
    canMoveDown: Boolean,
    canRename: Boolean,
    canRemove: Boolean,
    onMoveUp: () -> Unit,
    onMoveDown: () -> Unit,
    onRename: () -> Unit,
    onRemove: () -> Unit,
) {
    JSectionHeader(title) {
        if (canMoveUp || canMoveDown) {
            JIconButton(
                icon = PersonaIcons.queueUp,
                contentDescription = stringResource(R.string.settings_sidebar_pages_move_up, title),
                onClick = onMoveUp,
                enabled = canMoveUp,
                raised = false,
            )
            JIconButton(
                icon = PersonaIcons.down,
                contentDescription = stringResource(R.string.settings_sidebar_pages_move_down, title),
                onClick = onMoveDown,
                enabled = canMoveDown,
                raised = false,
            )
        }
        if (canRename) {
            JIconButton(
                icon = PersonaIcons.edit,
                contentDescription = stringResource(R.string.settings_sidebar_pages_rename_group, title),
                onClick = onRename,
                raised = false,
            )
        }
        if (canRemove) {
            JIconButton(
                icon = PersonaIcons.delete,
                contentDescription = stringResource(R.string.settings_sidebar_pages_remove_group, title),
                onClick = onRemove,
                raised = false,
            )
        }
    }
}

@Composable
private fun SidebarOrganizerPageRow(
    page: SidebarOrganizerPage,
    visibility: SidebarVisibility,
    shownInList: Boolean,
    readOnly: Boolean,
    canMoveUp: Boolean,
    canMoveDown: Boolean,
    canAssignGroup: Boolean,
    onMoveUp: () -> Unit,
    onMoveDown: () -> Unit,
    onPickGroup: () -> Unit,
    onToggleShown: (Boolean) -> Unit,
) {
    val statusText = stringResource(
        if (shownInList) R.string.settings_sidebar_pages_in_list
        else R.string.settings_sidebar_pages_in_more,
    )
    JRow(
        title = page.label,
        titleLines = Int.MAX_VALUE,
        subtitle = statusText,
        leadingIcon = page.icon,
        chevron = false,
        modifier = Modifier.testTag("sidebar-organizer-row-${page.key}"),
        trailing = {
            val label = stringResource(R.string.settings_sidebar_list_page, page.label)
            JSwitch(
                checked = shownInList,
                onCheckedChange = onToggleShown,
                enabled = !readOnly,
                modifier = Modifier.testTag("sidebar-organizer-toggle-${page.key}").semantics {
                    contentDescription = label
                    stateDescription = statusText
                },
            )
        },
    )
    if (readOnly) return
    Row(Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
        JIconButton(PersonaIcons.queueUp, stringResource(R.string.settings_sidebar_pages_move_up, page.label),
            onMoveUp, Modifier.testTag("sidebar-organizer-up-${page.key}"), enabled = canMoveUp, raised = false)
        JIconButton(PersonaIcons.down, stringResource(R.string.settings_sidebar_pages_move_down, page.label),
            onMoveDown, Modifier.testTag("sidebar-organizer-down-${page.key}"), enabled = canMoveDown, raised = false)
        if (canAssignGroup) {
            JIconButton(PersonaIcons.folder, stringResource(R.string.settings_sidebar_pages_page_group, page.label),
                onPickGroup, Modifier.testTag("sidebar-organizer-group-${page.key}"), raised = false)
        }
        if (visibility.editable && canOmitSidebarPage(page.key)) {
            Box(Modifier.weight(1f), contentAlignment = Alignment.CenterEnd) {
                SidebarVisibilityButton(page, visibility, omitted = true)
            }
        }
    }
}

@Composable
private fun SidebarGroupNameDialog(
    title: String,
    initialName: String,
    allowBlank: Boolean,
    helperText: String?,
    onDismiss: () -> Unit,
    onSave: (String) -> Unit,
) {
    var name by remember(initialName) { mutableStateOf(initialName) }
    val trimmed = name.trim()
    val valid = (allowBlank || trimmed.isNotEmpty()) && trimmed.codePointCount(0, trimmed.length) <= SIDEBAR_GROUP_TITLE_MAX
    JDialog(
        onDismiss = onDismiss,
        title = title,
        confirm = stringResource(R.string.settings_sidebar_pages_save) to { onSave(name) },
        confirmEnabled = valid,
        dismiss = stringResource(persona.core.designsystem.R.string.designsystem_cancel) to onDismiss,
    ) {
        JTextField(
            value = name,
            onValueChange = { next ->
                if (next.codePointCount(0, next.length) <= SIDEBAR_GROUP_TITLE_MAX) name = next
            },
            label = stringResource(R.string.settings_sidebar_pages_group_name),
            supportingText = helperText,
            singleLine = true,
            modifier = Modifier.fillMaxWidth().testTag("sidebar-organizer-group-name-input"),
        )
    }
}
