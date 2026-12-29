package persona.feature.assistant

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.api.canonicalSidebarPageKey
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JBadge
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JHue
import persona.core.designsystem.JIcon
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.NavItem
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SidebarIconColors
import persona.core.designsystem.SidebarIconMode
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.domain.navigation.SIDEBAR_SETTINGS_PAGE
import persona.core.domain.navigation.SidebarDisplay
import persona.core.domain.navigation.sidebarDisplay
import persona.core.domain.navigation.arrangeSidebarSections

internal data class SidebarPageEntry(
    val navKey: String,
    val label: String,
    val icon: PhIcon,
    val iconHue: JHue? = SidebarIconColors.builtinHue(navKey),
    val badge: Int = 0,
    val dot: Boolean = false,
    val selected: Boolean = false,
    val group: SidebarPageGroup? = null,
    val usesNavItemStyle: Boolean = false,
    val top: Boolean = false,
    val onClick: () -> Unit,
)

/** Ambient callback for opening Published Pages from the sidebar when Web Publishing is enabled on the Hub. */
internal val LocalSidebarPublishedPagesAction = compositionLocalOf<(() -> Unit)?> { null }

@Composable
internal fun buildSidebarPageEntries(
    onInbox: (() -> Unit)?,
    inboxCount: Int,
    showTodos: Boolean,
    onTodos: (() -> Unit)?,
    todoCount: Int,
    showSchedule: Boolean,
    showKnowledge: Boolean,
    onHealth: (() -> Unit)?,
    onInfo: (AssistantInfo) -> Unit,
    pages: List<NavItem>,
    onPage: (String) -> Unit,
    shadedPlace: String?,
    onSettings: (() -> Unit)? = null,
    settingsCount: Int = 0,
    settingsDot: Boolean = false,
    onOverview: (() -> Unit)? = null,
    overviewCount: Int = 0,
    overviewDot: Boolean = false,
    tasksSplit: SidebarTasksSplit? = null,
    onHomeTerminal: (() -> Unit)? = null,
    onPublishedPages: (() -> Unit)? = null,
): List<SidebarPageEntry> = buildList {
    if (onOverview != null) {
        add(SidebarPageEntry(
            navKey = "home",
            label = stringResource(R.string.assistant_overview_title),
            icon = PersonaIcons.home,
            badge = overviewCount,
            dot = overviewDot,
            selected = shadedPlace == AssistantSidebarShade.Overview,
            onClick = onOverview,
        ))
    }
    if (onInbox != null) {
        add(SidebarPageEntry(
            navKey = "inbox",
            label = stringResource(R.string.assistant_origin_inbox),
            icon = PersonaIcons.inbox,
            badge = inboxCount,
            selected = shadedPlace == AssistantSidebarShade.Inbox,
            onClick = onInbox,
        ))
    }
    if (tasksSplit?.onCoreTasks != null) {
        add(SidebarPageEntry(
            navKey = "tasks",
            label = stringResource(R.string.assistant_tasks),
            icon = PersonaIcons.goal,
            badge = todoCount,
            selected = shadedPlace == AssistantSidebarShade.Tasks,
            onClick = tasksSplit.onCoreTasks,
        ))
        tasksSplit.onPersonalTodos?.let { openPersonal ->
            add(SidebarPageEntry(
                navKey = "todos",
                label = stringResource(R.string.assistant_personal_todos),
                icon = PersonaIcons.todo,
                selected = shadedPlace == AssistantSidebarShade.PersonalTodos,
                onClick = openPersonal,
            ))
        }
    } else if (showTodos && onTodos != null) {
        add(SidebarPageEntry(
            navKey = "todos",
            label = stringResource(R.string.assistant_todos),
            icon = PersonaIcons.todo,
            badge = todoCount,
            selected = shadedPlace == AssistantSidebarShade.Todos,
            onClick = onTodos,
        ))
    }
    if (showSchedule) {
        add(SidebarPageEntry(
            navKey = "routines",
            label = stringResource(AssistantInfo.Schedule.title),
            icon = PersonaIcons.schedule,
            selected = shadedPlace == AssistantSidebarShade.Schedule,
            onClick = { onInfo(AssistantInfo.Schedule) },
        ))
    }
    if (showKnowledge) {
        add(SidebarPageEntry(
            navKey = "kb",
            label = stringResource(AssistantInfo.Knowledge.title),
            icon = PersonaIcons.knowledge,
            selected = shadedPlace == AssistantSidebarShade.Knowledge,
            onClick = { onInfo(AssistantInfo.Knowledge) },
        ))
    }
    if (onHealth != null) {
        add(SidebarPageEntry(
            navKey = "health",
            label = stringResource(R.string.assistant_health),
            icon = PersonaIcons.health,
            selected = shadedPlace == AssistantSidebarShade.Health,
            onClick = onHealth,
        ))
    }
    if (onHomeTerminal != null) {
        add(SidebarPageEntry(
            navKey = "terminal",
            label = stringResource(R.string.assistant_terminal),
            icon = PersonaIcons.terminal,
            selected = shadedPlace == AssistantSidebarShade.Terminal,
            onClick = onHomeTerminal,
        ))
    }
    val effectivePublishedPages = onPublishedPages ?: LocalSidebarPublishedPagesAction.current
    if (effectivePublishedPages != null) {
        add(SidebarPageEntry(
            navKey = "published",
            label = stringResource(persona.core.designsystem.R.string.designsystem_web_publishing_page_title),
            icon = PersonaIcons.servedPage,
            selected = shadedPlace == AssistantSidebarShade.Published,
            onClick = effectivePublishedPages,
        ))
    }
    pages.forEach { page ->
        val navKey = canonicalSidebarPageKey(page.key)
        val group = page.groupId?.takeIf(String::isNotEmpty)?.let { id ->
            SidebarPageGroup(id = id, title = page.groupTitle?.takeIf(String::isNotEmpty))
        }
        add(SidebarPageEntry(
            navKey = navKey,
            label = page.label,
            icon = page.icon,
            iconHue = SidebarIconColors.resolveHue(navKey, page.iconHue),
            badge = page.badge,
            dot = page.dot,
            selected = shadedPlace == page.key,
            group = group,
            usesNavItemStyle = true,
            onClick = { onPage(page.key) },
        ))
    }
    if (onSettings != null) {
        add(SidebarPageEntry(
            navKey = SIDEBAR_SETTINGS_PAGE,
            label = stringResource(R.string.assistant_open_settings),
            icon = PersonaIcons.settings,
            badge = settingsCount,
            dot = settingsDot,
            onClick = onSettings,
        ))
    }
}

@Composable
internal fun visibleSidebarDisplay(
    entries: List<SidebarPageEntry>,
    state: SidebarNavigationState,
): SidebarDisplay? {
    val navigation = remember(state) { state.sidebarDisplay() }
    val arranged = persona.core.domain.navigation.arrangeSidebarPages(
        pages = entries,
        prefs = navigation.prefs,
        keyOf = { it.navKey },
        groupOf = { it.group },
        topOf = { it.top },
        sidebarOmitted = navigation.omitted,
        sidebarEnabled = navigation.enabled,
        legacySidebar = navigation.legacySidebar,
    )
    return navigation.takeIf { arranged.shown.isNotEmpty() || arranged.more.isNotEmpty() }
}

/**
 * Draws the sidebar's page sections in synced user order and groups, folding secondary and unplaced pages into an
 * expandable More section at the end of the default Pages group (single source of truth with Web `sidebar-pages.ts`).
 */
internal fun LazyListScope.sidebarPageSections(
    entries: List<SidebarPageEntry>,
    prefs: SidebarPrefs,
    drawer: Boolean,
    merged: Boolean,
    moreExpanded: Boolean,
    iconMode: SidebarIconMode? = null,
    sidebarOmitted: List<String> = emptyList(),
    sidebarEnabled: List<String> = emptyList(),
    legacySidebar: Boolean = false,
    narrowDrawer: Boolean = false,
    onToggleMore: () -> Unit,
) {
    if (narrowDrawer) {
        sidebarNavGridSections(entries, prefs, moreExpanded, iconMode, sidebarOmitted, sidebarEnabled, legacySidebar, onToggleMore)
        return
    }
    val arranged = arrangeSidebarSections(
        pages = entries,
        prefs = prefs,
        keyOf = { it.navKey },
        groupOf = { it.group },
        topOf = { it.top },
        sidebarOmitted = sidebarOmitted,
        sidebarEnabled = sidebarEnabled,
        legacySidebar = legacySidebar,
    )
    val visibleSections = arranged.sections.filter { section ->
        section.pages.isNotEmpty() || (section.id == "" && arranged.more.isNotEmpty())
    }
    val singleDefaultSection = visibleSections.size == 1 && visibleSections[0].id == "" && visibleSections[0].title == null
    if (singleDefaultSection && !drawer && !merged) {
        item(key = "sidebar-pages-legacy-header") { JSectionHeader(stringResource(R.string.assistant_sidebar_pages)) }
    }
    visibleSections.forEach { section ->
        val isDefaultGroup = section.id == ""
        if (!singleDefaultSection) {
            item(key = "sidebar-page-group-${section.id}") {
                val heading = section.title ?: stringResource(R.string.assistant_sidebar_pages)
                JSectionHeader(heading, sub = merged)
            }
        }
        val groupPages = section.pages
        val hasMore = isDefaultGroup && arranged.more.isNotEmpty()
        val expandedMoreCount = if (hasMore && moreExpanded) arranged.more.size else 0
        val totalRows = groupPages.size + (if (hasMore) 1 else 0) + expandedMoreCount
        var rowIndex = 0
        groupPages.forEach { entry ->
            val position = GroupPosition.of(rowIndex++, totalRows)
            item(key = "sidebar-page-${section.id}-${entry.navKey}") {
                JGroupItem(position) { SidebarPageRow(entry, iconMode = iconMode) }
            }
        }
        if (hasMore) {
            val togglePosition = GroupPosition.of(rowIndex++, totalRows)
            val moreItems = arranged.more
            item(key = "sidebar-pages-more-toggle") {
                JGroupItem(togglePosition) {
                    SidebarMoreToggleRow(
                        moreItems = moreItems,
                        expanded = moreExpanded,
                        onToggle = onToggleMore,
                    )
                }
            }
            if (moreExpanded) {
                moreItems.forEach { entry ->
                    val position = GroupPosition.of(rowIndex++, totalRows)
                    item(key = "sidebar-more-page-${entry.navKey}") {
                        JGroupItem(position) {
                            SidebarPageRow(entry, iconMode = iconMode, modifier = Modifier.testTag("sidebar-more-item-${entry.navKey}"))
                        }
                    }
                }
            }
        }
    }
}

@Composable
internal fun SidebarPageRow(
    entry: SidebarPageEntry,
    modifier: Modifier = Modifier,
    iconMode: SidebarIconMode? = null,
) {
    val store = LocalAppStyleStore.current
    val resolvedMode = iconMode ?: if (store != null) store.sidebarIconMode.collectAsState().value else SidebarIconMode.Default
    val iconTint = SidebarIconColors.iconTint(PersonaTheme.palette, resolvedMode, entry.iconHue, entry.selected)
    if (entry.usesNavItemStyle) {
        JRow(
            title = entry.label,
            modifier = modifier,
            onClick = entry.onClick,
            leading = {
                if (iconTint != null) JIcon(entry.icon, null, tint = iconTint)
                else JIcon(entry.icon, null)
            },
            chevron = true,
            selected = entry.selected,
            trailing = {
                if (entry.badge > 0) JBadge(entry.badge)
                else if (entry.dot) JStatusDot(Status.NeedsYou, Modifier.testTag("sidebar-page-dot-${entry.navKey}"), breathes = false)
            },
        )
    } else {
        JRow(
            title = entry.label,
            modifier = modifier,
            leadingIcon = entry.icon,
            leadingIconTint = iconTint,
            onClick = entry.onClick,
            selected = entry.selected,
            trailing = when {
                entry.badge > 0 -> ({ JBadge(entry.badge) })
                entry.dot -> ({ JStatusDot(Status.NeedsYou, Modifier.testTag("sidebar-page-dot-${entry.navKey}"), breathes = false) })
                else -> null
            },
        )
    }
}

@Composable
private fun SidebarMoreToggleRow(
    moreItems: List<SidebarPageEntry>,
    expanded: Boolean,
    onToggle: () -> Unit,
) {
    val summary = sidebarMoreSummary(moreItems)
    val moreBadge = summary.badgeCount
    val selectedHidden = summary.hasSelected
    val showDot = !expanded && summary.showDot
    JRow(
        title = stringResource(R.string.assistant_sidebar_more_pages),
        modifier = Modifier.testTag("sidebar-more-toggle"),
        leadingIcon = PersonaIcons.more,
        onClick = onToggle,
        chevron = false,
        selected = !expanded && selectedHidden,
        trailing = {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                if (!expanded) {
                    if (moreBadge > 0) JBadge(moreBadge)
                    else if (showDot) JStatusDot(Status.NeedsYou, Modifier.testTag("sidebar-more-dot"), breathes = false)
                }
                JIcon(
                    if (expanded) PersonaIcons.collapse else PersonaIcons.expand,
                    contentDescription = stringResource(
                        if (expanded) R.string.assistant_sidebar_more_collapse
                        else R.string.assistant_sidebar_more_expand,
                    ),
                )
            }
        },
    )
}
