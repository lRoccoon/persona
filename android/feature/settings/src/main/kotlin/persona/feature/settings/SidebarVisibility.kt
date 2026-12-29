package persona.feature.settings

import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import kotlinx.coroutines.launch
import persona.core.domain.navigation.HEALTH_EXTENSION_PAGE_KEY
import persona.core.domain.navigation.isSidebarPageVisible
import persona.core.domain.navigation.sidebarDisplay
import persona.core.domain.navigation.withTurnedOnSidebarPage
import persona.core.contracts.api.NavigationSyncStatus
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.SidebarNavigationStore
import persona.core.contracts.api.canOmitSidebarPage
import persona.core.contracts.api.canonicalSidebarPageKey
import persona.core.contracts.api.isBuiltInSidebarPage
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JToastState
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens

internal class SidebarVisibility(
    val hidden: List<SidebarOrganizerPage>,
    val editable: Boolean,
    val saving: String?,
    val canEditPage: (SidebarOrganizerPage) -> Boolean,
    val change: (SidebarOrganizerPage, Boolean) -> Unit,
)

@Composable
internal fun rememberSidebarVisibility(
    store: SidebarNavigationStore,
    state: SidebarNavigationState,
    pages: List<SidebarOrganizerPage>,
    toast: JToastState,
): SidebarVisibility {
    val scope = rememberCoroutineScope()
    val resources = LocalResources.current
    var saving by remember(store) { mutableStateOf<String?>(null) }
    val hidden = remember(pages, state) {
        val display = state.sidebarDisplay()
        val omittedSet = display.omitted.mapTo(HashSet(), ::canonicalSidebarPageKey)
        val enabledSet = buildSet {
            display.enabled.mapTo(this, ::canonicalSidebarPageKey)
            if (display.legacySidebar) {
                for (page in pages) {
                    val key = canonicalSidebarPageKey(page.key)
                    if (!isBuiltInSidebarPage(key)) add(key)
                }
            }
        }
        pages.filter { page ->
            val key = canonicalSidebarPageKey(page.key)
            canOmitSidebarPage(key) && !isSidebarPageVisible(key, enabledSet, omittedSet)
        }
    }
    val readOnly = state.syncStatus == NavigationSyncStatus.ReadOnly
    val editable = !readOnly && (
        state.canEditEnabled ||
            state.canEditVisibility ||
            state.syncStatus == NavigationSyncStatus.LocalOnly
        )
    val canEditPage: (SidebarOrganizerPage) -> Boolean = { page ->
        val key = canonicalSidebarPageKey(page.key)
        canOmitSidebarPage(key) && if (state.legacySidebar && !isBuiltInSidebarPage(key)) state.canEditVisibility else editable
    }
    return SidebarVisibility(hidden, editable, saving, canEditPage) { page, hide ->
        if (saving == null) {
            saving = page.key
            scope.launch {
                try {
                    val key = canonicalSidebarPageKey(page.key)
                    val useLegacyExtensionOmit = state.legacySidebar && !isBuiltInSidebarPage(key)
                    val saved = if (useLegacyExtensionOmit) {
                        store.setOmitted(key, hide)
                    } else {
                        val hadHealthExtensionEnabled = key == "health" &&
                            HEALTH_EXTENSION_PAGE_KEY in store.state.value.sidebarEnabled.map(::canonicalSidebarPageKey)
                        val enableOk = store.setEnabled(key, !hide)
                        val disableHealthExtOk = if (enableOk && hide && hadHealthExtensionEnabled) {
                            store.setEnabled(HEALTH_EXTENSION_PAGE_KEY, false)
                        } else enableOk
                        if (!disableHealthExtOk) {
                            false
                        } else {
                            val afterEnable = store.state.value
                            val omittedCanon = afterEnable.sidebarOmitted.map(::canonicalSidebarPageKey)
                            val omitMirrorKey = when {
                                !isBuiltInSidebarPage(key) -> key
                                hadHealthExtensionEnabled -> HEALTH_EXTENSION_PAGE_KEY
                                else -> null
                            }
                            val omitSyncOk = if (hide) {
                                // Mirror extension hides into v1 sidebar_omitted so N-1 clients also hide the extension.
                                if (omitMirrorKey != null && afterEnable.canEditVisibility && omitMirrorKey !in omittedCanon) {
                                    store.setOmitted(omitMirrorKey, true)
                                } else true
                            } else {
                                val clearPrimaryOk = if (key in omittedCanon) {
                                    if (afterEnable.canEditVisibility) store.setOmitted(key, false) else false
                                } else true
                                val clearHealthExtOk = if (clearPrimaryOk && key == "health" && HEALTH_EXTENSION_PAGE_KEY in omittedCanon) {
                                    if (afterEnable.canEditVisibility) store.setOmitted(HEALTH_EXTENSION_PAGE_KEY, false) else false
                                } else clearPrimaryOk
                                clearHealthExtOk
                            }
                            if (omitSyncOk && !hide) {
                                // Re-read latest prefs after suspending visibility writes so concurrent refreshes
                                // or WebSocket pushes are not overwritten by a stale pre-write snapshot (#44659).
                                val latestPrefs = store.state.value.prefs
                                val nextPrefs = latestPrefs.withTurnedOnSidebarPage(key)
                                if (nextPrefs != latestPrefs) store.update(nextPrefs)
                            }
                            omitSyncOk
                        }
                    }
                    val message = when {
                        !saved -> R.string.settings_sidebar_visibility_failed
                        hide -> R.string.settings_sidebar_hidden_done
                        else -> R.string.settings_sidebar_restored_done
                    }
                    toast.show(FeedbackNotice(resources.getString(message, page.label),
                        style = if (saved) FeedbackStyle.Success else FeedbackStyle.Error))
                } finally {
                    saving = null
                }
            }
        }
    }
}

internal fun LazyListScope.hiddenSidebarEntries(visibility: SidebarVisibility) {
    if (!visibility.editable && visibility.hidden.isEmpty()) return
    item("sidebar-hidden-header") {
        JSectionHeader(stringResource(R.string.settings_sidebar_hidden_title))
        val hint = when {
            !visibility.editable -> R.string.settings_sidebar_hidden_read_only
            visibility.hidden.isEmpty() -> R.string.settings_sidebar_hidden_empty
            else -> R.string.settings_sidebar_hidden_hint
        }
        Text(stringResource(hint), Modifier.padding(bottom = Tokens.Space.s), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
    }
    visibility.hidden.forEachIndexed { index, page ->
        item("sidebar-hidden-${page.key}") {
            JGroupItem(GroupPosition.of(index, visibility.hidden.size)) {
                val hidden = stringResource(R.string.settings_sidebar_hidden_title)
                JRow(page.label, Modifier.semantics(mergeDescendants = true) { stateDescription = hidden },
                    leadingIcon = page.icon, titleLines = Int.MAX_VALUE, trailing = {
                        if (visibility.canEditPage(page)) SidebarVisibilityButton(page, visibility, omitted = false)
                    })
            }
        }
    }
}

@Composable
internal fun SidebarVisibilityButton(page: SidebarOrganizerPage, visibility: SidebarVisibility, omitted: Boolean) {
    if (!visibility.canEditPage(page)) return
    val description = stringResource(if (omitted) R.string.settings_sidebar_hide_page else R.string.settings_sidebar_restore_page, page.label)
    val busy = visibility.saving == page.key
    val saving = stringResource(R.string.settings_layout_saving)
    JButton(
        text = stringResource(if (omitted) R.string.settings_sidebar_hide else R.string.settings_sidebar_restore),
        modifier = Modifier.semantics {
            contentDescription = description
            if (busy) stateDescription = saving
        },
        kind = if (omitted) JButtonKind.Quiet else JButtonKind.Secondary,
        size = JButtonSize.Small,
        enabled = visibility.saving == null,
        loading = busy,
        onClick = { visibility.change(page, omitted) },
    )
}
