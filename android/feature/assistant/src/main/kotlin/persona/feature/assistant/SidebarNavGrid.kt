package persona.feature.assistant

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JBadge
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JHue
import persona.core.designsystem.JIcon
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SidebarIconColors
import persona.core.designsystem.SidebarIconMode
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.domain.navigation.arrangeSidebarSections

private const val NARROW_NAV_GRID_MAX_COLUMNS = 4
private const val EXTENSION_PAGE_PREFIX = "p:"

/** Shared badge / dot / selection summary for hidden pages under "More" (grid tile and list row). */
internal data class SidebarMoreSummary(
    val badgeCount: Int,
    val hasSelected: Boolean,
    val hasDot: Boolean,
) {
    val showDot: Boolean get() = badgeCount == 0 && (hasDot || hasSelected)
}

internal fun sidebarMoreSummary(moreItems: List<SidebarPageEntry>): SidebarMoreSummary = SidebarMoreSummary(
    badgeCount = moreItems.sumOf { it.badge },
    hasSelected = moreItems.any { it.selected },
    hasDot = moreItems.any { it.dot },
)

/**
 * Column count for the narrow drawer horizontal page icon grid:
 * - 0 items: 0 (nothing rendered)
 * - 1..4 items: single row with [itemCount] columns (1 centers a lone "More" tile)
 * - 5..6 items: balanced 3 columns
 * - 7+ items: capped at 4 columns per row
 */
internal fun narrowNavGridColumns(itemCount: Int): Int = when {
    itemCount <= 0 -> 0
    itemCount <= NARROW_NAV_GRID_MAX_COLUMNS -> itemCount
    itemCount <= 6 -> 3
    else -> NARROW_NAV_GRID_MAX_COLUMNS
}

/**
 * Renders narrow-drawer pages aligned with Web Mobile `<NavGrid>`:
 * - Default-group built-in pages + `More` in a compact horizontal icon grid (max 4 columns, no "Pages" heading).
 * - Expanding `More` reveals all hidden pages inline (always keeping Settings reachable).
 * - Ungrouped extension pages (`p:*`) and custom/extension groups stay concise rows.
 */
internal fun LazyListScope.sidebarNavGridSections(
    entries: List<SidebarPageEntry>,
    prefs: SidebarPrefs,
    moreExpanded: Boolean,
    iconMode: SidebarIconMode? = null,
    sidebarOmitted: List<String> = emptyList(),
    sidebarEnabled: List<String> = emptyList(),
    legacySidebar: Boolean = false,
    onToggleMore: () -> Unit,
) {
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
    val defaultSection = arranged.sections.firstOrNull { it.id == "" }
    val defaultPages = defaultSection?.pages.orEmpty()
    val builtInPages = defaultPages.filterNot { it.navKey.startsWith(EXTENSION_PAGE_PREFIX) }
    val extensionPages = defaultPages.filter { it.navKey.startsWith(EXTENSION_PAGE_PREFIX) }
    val moreItems = arranged.more
    val hasMore = moreItems.isNotEmpty()
    val gridItemCount = builtInPages.size + if (hasMore) 1 else 0

    if (gridItemCount > 0) {
        item(key = "sidebar-nav-grid") {
            SidebarNavGrid(
                pages = builtInPages,
                moreItems = moreItems,
                moreExpanded = moreExpanded,
                iconMode = iconMode,
                onToggleMore = onToggleMore,
            )
        }
    }
    if (hasMore && moreExpanded) {
        moreItems.forEachIndexed { index, entry ->
            val position = GroupPosition.of(index, moreItems.size)
            item(key = "sidebar-more-page-${entry.navKey}") {
                JGroupItem(position) {
                    SidebarPageRow(
                        entry = entry,
                        modifier = Modifier.testTag("sidebar-more-item-${entry.navKey}"),
                        iconMode = iconMode,
                    )
                }
            }
        }
    }
    if (extensionPages.isNotEmpty()) {
        extensionPages.forEachIndexed { index, entry ->
            val position = GroupPosition.of(index, extensionPages.size)
            item(key = "sidebar-page--${entry.navKey}") {
                JGroupItem(position) {
                    SidebarPageRow(entry = entry, iconMode = iconMode)
                }
            }
        }
    }
    arranged.sections
        .filter { it.id != "" && it.pages.isNotEmpty() }
        .forEach { section ->
            item(key = "sidebar-page-group-${section.id}") {
                JSectionHeader(section.title ?: stringResource(R.string.assistant_sidebar_pages))
            }
            section.pages.forEachIndexed { index, entry ->
                val position = GroupPosition.of(index, section.pages.size)
                item(key = "sidebar-page-${section.id}-${entry.navKey}") {
                    JGroupItem(position) {
                        SidebarPageRow(entry = entry, iconMode = iconMode)
                    }
                }
            }
        }
}

private sealed interface NavGridCell {
    data class Page(val entry: SidebarPageEntry) : NavGridCell
    data class More(val items: List<SidebarPageEntry>) : NavGridCell
}

@Composable
private fun SidebarNavGrid(
    pages: List<SidebarPageEntry>,
    moreItems: List<SidebarPageEntry>,
    moreExpanded: Boolean,
    iconMode: SidebarIconMode?,
    onToggleMore: () -> Unit,
) {
    val cells = buildList {
        pages.forEach { add(NavGridCell.Page(it)) }
        if (moreItems.isNotEmpty()) add(NavGridCell.More(moreItems))
    }
    val columns = narrowNavGridColumns(cells.size)
    if (columns <= 0) return
    val store = LocalAppStyleStore.current
    val resolvedMode = iconMode ?: if (store != null) store.sidebarIconMode.collectAsState().value else SidebarIconMode.Default
    val moreLabel = stringResource(R.string.assistant_sidebar_more_pages)
    val moreStateDescription = stringResource(
        if (moreExpanded) R.string.assistant_sidebar_more_collapse else R.string.assistant_sidebar_more_expand,
    )
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("sidebar-nav-grid")
            .padding(vertical = Tokens.Space.xs),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        cells.chunked(columns).forEach { rowCells ->
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                rowCells.forEach { cell ->
                    when (cell) {
                        is NavGridCell.Page -> {
                            val entry = cell.entry
                            SidebarNavGridTile(
                                label = entry.label,
                                icon = entry.icon,
                                iconHue = entry.iconHue,
                                iconMode = resolvedMode,
                                badge = entry.badge,
                                showDot = entry.badge == 0 && entry.dot,
                                selected = entry.selected,
                                highlighted = entry.selected,
                                stateText = null,
                                onClick = entry.onClick,
                                modifier = Modifier
                                    .weight(1f)
                                    .testTag("sidebar-nav-grid-${entry.navKey}"),
                            )
                        }
                        is NavGridCell.More -> {
                            val summary = sidebarMoreSummary(cell.items)
                            val showCollapsedIndicator = !moreExpanded
                            SidebarNavGridTile(
                                label = moreLabel,
                                icon = PersonaIcons.more,
                                iconHue = null,
                                iconMode = resolvedMode,
                                badge = if (showCollapsedIndicator) summary.badgeCount else 0,
                                showDot = showCollapsedIndicator && summary.showDot,
                                selected = !moreExpanded && summary.hasSelected,
                                highlighted = moreExpanded || summary.hasSelected,
                                stateText = moreStateDescription,
                                onClick = onToggleMore,
                                modifier = Modifier
                                    .weight(1f)
                                    .testTag("sidebar-more-toggle"),
                            )
                        }
                    }
                }
                repeat(columns - rowCells.size) {
                    Spacer(Modifier.weight(1f))
                }
            }
        }
    }
}

@Composable
private fun SidebarNavGridTile(
    label: String,
    icon: PhIcon,
    iconHue: JHue?,
    iconMode: SidebarIconMode,
    badge: Int,
    showDot: Boolean,
    selected: Boolean,
    highlighted: Boolean,
    stateText: String?,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val iconTint = SidebarIconColors.iconTint(palette, iconMode, iconHue, selected)
    val resolvedTint = iconTint ?: if (highlighted) palette.ink else palette.ink2
    Column(
        modifier = modifier
            .heightIn(min = Tokens.MinTouch.android)
            .clip(PersonaTheme.shapes.controlShape)
            .then(if (highlighted) Modifier.background(palette.surfaceStrong) else Modifier)
            .clickable(role = Role.Button, onClick = onClick)
            .semantics(mergeDescendants = true) {
                this.selected = selected
                if (stateText != null) stateDescription = stateText
            }
            .padding(horizontal = Tokens.Space.xxs, vertical = Tokens.Space.sm),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Box(
            modifier = Modifier.defaultMinSize(
                minWidth = Tokens.MinTouch.android,
                minHeight = Tokens.Size.icon + Tokens.Space.xs,
            ),
            contentAlignment = Alignment.Center,
        ) {
            JIcon(
                icon = icon,
                contentDescription = null,
                size = Tokens.Size.iconXS,
                tint = resolvedTint,
            )
            when {
                badge > 0 -> JBadge(badge, Modifier.align(Alignment.TopEnd))
                showDot -> JStatusDot(
                    status = Status.NeedsYou,
                    modifier = Modifier
                        .align(Alignment.TopEnd)
                        .padding(top = Tokens.Space.xxs, end = Tokens.Space.m),
                    size = Tokens.Size.dotS,
                    breathes = false,
                )
            }
        }
        Text(
            text = label,
            style = PersonaTheme.type.micro.copy(
                fontWeight = if (highlighted) FontWeight.Medium else PersonaTheme.type.micro.fontWeight,
            ),
            color = if (highlighted) palette.ink else palette.ink2,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            textAlign = TextAlign.Center,
        )
    }
}
