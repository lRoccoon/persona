package persona.feature.assistant

import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.NavItem
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.icons.PersonaIcons

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class SidebarPageSectionsTest {
    @get:Rule val rule = createComposeRule()

    @Test fun defaultVisibilityHidesAllPagesUntilOptedIn() {
        var opened: String? = null
        var moreExpanded by mutableStateOf(false)
        val extensions = listOf(
            NavItem("extension:ext/ungrouped", "Ungrouped Ext", PersonaIcons.skills, badge = 2),
            NavItem("extension:fin/p1", "Fin 1", PersonaIcons.skills, groupId = "finance", groupTitle = "Finance"),
            NavItem("extension:fin/p2", "Fin 2", PersonaIcons.skills, groupId = "finance", groupTitle = "Finance"),
            NavItem("extension:fin/p3", "Fin 3", PersonaIcons.skills, groupId = "finance", groupTitle = "Finance"),
            NavItem("extension:fin/p4", "Fin 4", PersonaIcons.skills, groupId = "finance", groupTitle = "Finance"),
        )
        var enabled by mutableStateOf<List<String>>(emptyList())
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val entries = buildSidebarPageEntries(
                    onInbox = { opened = "inbox" },
                    inboxCount = 1,
                    showTodos = true,
                    onTodos = { opened = "todos" },
                    todoCount = 0,
                    showSchedule = true,
                    showKnowledge = true,
                    onHealth = { opened = "health" },
                    onInfo = { opened = it.name },
                    pages = extensions,
                    onPage = { opened = it },
                    shadedPlace = null,
                    onSettings = { opened = "settings" },
                    onPublishedPages = { opened = "published" },
                )
                LazyColumn {
                    sidebarPageSections(
                        entries = entries,
                        prefs = SidebarPrefs.Empty,
                        sidebarEnabled = enabled,
                        drawer = false,
                        merged = false,
                        moreExpanded = moreExpanded,
                        onToggleMore = { moreExpanded = !moreExpanded },
                    )
                }
            }
        }
        // Default v2: all built-in pages (including Settings) and extension pages stay hidden until opted in.
        rule.onAllNodesWithText("Inbox").assertCountEquals(0)
        rule.onAllNodesWithText("To-dos").assertCountEquals(0)
        rule.onAllNodesWithText("Finance").assertCountEquals(0)
        rule.onAllNodesWithText("Fin 1").assertCountEquals(0)
        rule.onAllNodesWithText("Fin 3").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-more-toggle").assertCountEquals(0)
        rule.onAllNodesWithText("Scheduled tasks").assertCountEquals(0)
        rule.onAllNodesWithText("Knowledge").assertCountEquals(0)
        rule.onAllNodesWithText("Health").assertCountEquals(0)
        rule.onAllNodesWithText("Ungrouped Ext").assertCountEquals(0)
        rule.onAllNodesWithText("Fin 4").assertCountEquals(0)
        rule.onAllNodesWithText("Settings").assertCountEquals(0)
        rule.onAllNodesWithText("Session info").assertCountEquals(0)
        rule.onAllNodesWithText("Launcher").assertCountEquals(0)

        // Opting extension pages in via sidebarEnabled reveals the first 3 grouped extensions and puts the rest under More.
        val extKeys = listOf("p:ext/ungrouped", "p:fin/p1", "p:fin/p2", "p:fin/p3", "p:fin/p4")
        rule.runOnIdle { enabled = extKeys }
        rule.waitForIdle()
        rule.onNodeWithText("Finance").assertExists()
        rule.onNodeWithText("Fin 1").assertExists()
        rule.onNodeWithText("Fin 3").assertExists()
        rule.onNodeWithTag("sidebar-more-toggle").assertExists().performClick()
        rule.onAllNodesWithTag("sidebar-more-item-published").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-more-item-routines").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-more-item-kb").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-more-item-health").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-more-item-settings").assertCountEquals(0)
        rule.onNodeWithTag("sidebar-more-item-p:ext/ungrouped").assertExists().performClick()
        assertEquals("extension:ext/ungrouped", opened)
        rule.onNodeWithTag("sidebar-more-item-p:fin/p4").assertExists()

        // Opting built-in pages in via sidebarEnabled reveals them and dispatches clicks.
        rule.runOnIdle { enabled = extKeys + listOf("routines", "kb", "health", "settings") }
        rule.waitForIdle()
        rule.onNodeWithTag("sidebar-more-item-routines").assertExists()
        rule.onNodeWithTag("sidebar-more-item-kb").assertExists()
        rule.onNodeWithTag("sidebar-more-item-health").assertExists()
        rule.onNodeWithTag("sidebar-more-item-settings").assertExists().performClick()
        assertEquals("settings", opened)

        // Collapsing hides them again.
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.onAllNodesWithTag("sidebar-more-item-settings").assertCountEquals(0)
    }

    @Test fun settingsFollowsCustomGroupsWhenOptedInAndHidesWhenDisabled() {
        var opened: String? = null
        var prefs by mutableStateOf(
            SidebarPrefs(
                groups = listOf(
                    SidebarPageGroup("u:daily", "Daily"),
                    SidebarPageGroup(""),
                ),
                assign = mapOf("inbox" to "u:daily", "settings" to "u:daily"),
            ),
        )
        var enabled by mutableStateOf(listOf("inbox", "todos", "p:fin/budget", "settings"))
        var moreExpanded by mutableStateOf(false)
        val ext = listOf(
            NavItem("extension:fin/budget", "Budget", PersonaIcons.skills, groupId = "finance", groupTitle = "Finance"),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val entries = buildSidebarPageEntries(
                    onInbox = {},
                    inboxCount = 0,
                    showTodos = true,
                    onTodos = {},
                    todoCount = 0,
                    showSchedule = false,
                    showKnowledge = false,
                    onHealth = null,
                    onInfo = {},
                    pages = ext,
                    onPage = {},
                    shadedPlace = null,
                    onSettings = { opened = "settings" },
                )
                LazyColumn {
                    sidebarPageSections(
                        entries = entries,
                        prefs = prefs,
                        sidebarEnabled = enabled,
                        drawer = true,
                        merged = false,
                        moreExpanded = moreExpanded,
                        onToggleMore = { moreExpanded = !moreExpanded },
                    )
                }
            }
        }
        rule.onNodeWithText("Daily").assertExists()
        rule.onNodeWithText("Pages").assertExists()
        rule.onNodeWithText("Finance").assertExists()
        rule.onNodeWithText("Budget").assertExists()
        rule.onNodeWithText("Settings").assertExists().performClick()
        assertEquals("settings", opened)
        // Todos is opted in without explicit shown placement -> sits under More.
        rule.onNodeWithTag("sidebar-more-toggle").assertExists()

        // Folding every enabled page under More keeps More visible and Settings inside More.
        opened = null
        prefs = SidebarPrefs(hidden = listOf("inbox", "todos", "p:fin/budget", "settings"))
        rule.waitForIdle()
        rule.onNodeWithTag("sidebar-more-toggle").assertExists().performClick()
        rule.onNodeWithTag("sidebar-more-item-settings").assertExists().performClick()
        assertEquals("settings", opened)

        // Resetting sidebarEnabled hides all sidebar pages (built-in including Settings, and extension pages).
        enabled = emptyList()
        rule.waitForIdle()
        rule.onAllNodesWithTag("sidebar-more-item-settings").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-more-item-p:fin/budget").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-more-toggle").assertCountEquals(0)
    }
}
