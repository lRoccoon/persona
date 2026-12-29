package persona.feature.assistant

import android.content.Context
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.isSelected
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.longClick
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import kotlinx.coroutines.runBlocking
import persona.core.contracts.api.AssistantSearchHit
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.LeaderCounts
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.AppStyle
import persona.core.designsystem.JAssistantSwitcherHeader
import persona.core.designsystem.LocalHomeDrawer
import persona.core.designsystem.NavItem
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SidebarIconMode
import persona.core.designsystem.icons.PersonaIcons
import persona.core.contracts.Direction
import persona.core.contracts.DirectionAgent
import persona.core.contracts.DirectionCounts
import persona.core.contracts.DirectionTask
import persona.core.contracts.DirectionTaskState
import persona.core.contracts.DirectionTree
import persona.core.designsystem.Status
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import java.io.File
import java.time.Instant

/**
 * Wave A-1 narrow non-merged sidebar drawer tests:
 * - Unified compact skeleton across Glass, Brief, and Board without changing wide or Merged sidebars.
 * - Single-row header (`[Assistant ∨]`, search toggle + auto-focus + clear collapse, main icon + selected/status/menu).
 * - Horizontal NavGrid (<= 4 columns, centered lone More tile, Colored/Monochrome icons, Settings always reachable).
 * - Collapsible "Persona Chats" header with folded summary + compact compose icon, and no narrow bottom footer.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w400dp-h1200dp-xhdpi")
class NarrowSidebarDrawerTest {
    @get:Rule val rule = createComposeRule()

    private val context get() = ApplicationProvider.getApplicationContext<Context>()

    @Before
    @After
    fun clearFoldPrefs() {
        context.getSharedPreferences(SidebarFoldStore.PREFS_NAME, Context.MODE_PRIVATE)
            .edit().clear().commit()
    }

    @Test fun navGridColumnsCapsAtFourAndCentersSingleMoreTile() {
        assertEquals(0, narrowNavGridColumns(0))
        assertEquals(1, narrowNavGridColumns(1))
        assertEquals(2, narrowNavGridColumns(2))
        assertEquals(3, narrowNavGridColumns(3))
        assertEquals(4, narrowNavGridColumns(4))
        assertEquals(3, narrowNavGridColumns(5))
        assertEquals(3, narrowNavGridColumns(6))
        assertEquals(4, narrowNavGridColumns(7))
        assertEquals(4, narrowNavGridColumns(8))
        assertEquals(4, narrowNavGridColumns(10))
    }

    @Test fun narrowHeaderTogglesSearchCollapsesOnClearAndShowsCompactSingleLineSwitcherAcrossStyles() {
        var style by mutableStateOf(AppStyle.Glass)
        var query by mutableStateOf("")
        var active by mutableStateOf<SessionKey?>(SessionKey("hub", "main"))
        var mainClicked = 0
        var newClicked = 0
        var settingsClicked = 0
        var copiedMain = false
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle")
        val chat = Session(machineId = "hub", sessionId = "c1", title = "周报整理", status = "idle")
        val enabledNav = SidebarNavigationState(
            prefs = SidebarPrefs(shown = listOf("inbox", "todos")),
            sidebarEnabled = listOf("inbox", "todos", "routines", "settings"),
        )
        rule.setContent {
            PersonaTheme(style = style, darkTheme = true, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeDrawer provides (style == AppStyle.Glass)) {
                    Box(Modifier.width(340.dp).height(900.dp).background(PersonaTheme.palette.background)) {
                        AssistantDrawer(
                            query = query,
                            onQuery = { query = it },
                            groups = ConversationGroups(main, emptyList(), listOf(chat), recent = listOf(chat)),
                            active = active,
                            hasMain = true,
                            onEnd = null,
                            onMain = { mainClicked++ },
                            onOpen = {},
                            onInfo = {},
                            onNew = { newClicked++ },
                            onSettings = { settingsClicked++ },
                            onCopy = { if (it.sessionId == "main") copiedMain = true },
                            onInbox = {},
                            inboxCount = 2,
                            onTodos = {},
                            todoCount = 1,
                            navigation = enabledNav,
                            switcher = { head, trailing, _ ->
                                JAssistantSwitcherHeader(
                                    name = "助手",
                                    status = "在线 · example-hub-host",
                                    expanded = false,
                                    onClick = {},
                                    modifier = head,
                                    avatar = {},
                                    trailing = trailing,
                                )
                            },
                        )
                    }
                }
            }
        }
        for (nextStyle in AppStyle.entries) {
            rule.runOnIdle { style = nextStyle }
            rule.waitForIdle()
            // Single-line compact switcher: hub host status is not rendered visually, but TalkBack still speaks it.
            rule.onAllNodesWithText("在线 · example-hub-host").assertCountEquals(0)
            rule.onNodeWithContentDescription("助手，在线 · example-hub-host").assertExists()
            // Inline search is hidden by default; no giant "新对话" pill button or "页面" heading.
            rule.onAllNodesWithTag("sidebar-inline-search").assertCountEquals(0)
            rule.onAllNodesWithText("新对话").assertCountEquals(0)
            rule.onAllNodesWithText("页面").assertCountEquals(0)
            // Horizontal NavGrid renders Inbox, To-dos, More on the same row.
            val inboxTop = rule.onNodeWithTag("sidebar-nav-grid-inbox").fetchSemanticsNode().boundsInRoot.top
            val todosTop = rule.onNodeWithTag("sidebar-nav-grid-todos").fetchSemanticsNode().boundsInRoot.top
            val moreTop = rule.onNodeWithTag("sidebar-more-toggle").fetchSemanticsNode().boundsInRoot.top
            assertEquals("Inbox and To-dos share one row in $nextStyle", inboxTop, todosTop, 2f)
            assertEquals("Inbox and More share one row in $nextStyle", inboxTop, moreTop, 2f)
            // Header main button reflects active selection.
            rule.onNodeWithTag("sidebar-header-main").assertIsSelected()
        }

        // Toggle inline search open, enter query, clear via clear button -> clears and collapses.
        rule.onNodeWithTag("sidebar-header-search").performClick()
        rule.onNodeWithTag("sidebar-inline-search").assertExists()
        rule.onNodeWithText("搜索对话").performTextInput("周报")
        assertEquals("周报", query)
        rule.onNodeWithContentDescription("清空搜索").performClick()
        assertEquals("", query)
        rule.onAllNodesWithTag("sidebar-inline-search").assertCountEquals(0)

        // Header main click + long-press action sheet + compose button on Persona 对话 header.
        rule.onNodeWithTag("sidebar-header-main").performClick()
        assertEquals(1, mainClicked)
        rule.onNodeWithTag("sidebar-header-main").performTouchInput { longClick() }
        rule.onNodeWithText("复制会话 ID").performClick()
        assertTrue(copiedMain)
        rule.onNodeWithTag("sidebar-new-chat").performClick()
        assertEquals(1, newClicked)
        // Host-protected Settings button stays reachable in the narrow drawer footer.
        rule.onNodeWithTag("sidebar-footer-settings").performClick()
        assertEquals(1, settingsClicked)

        // Moving active away from main clears main button selection.
        rule.runOnIdle { active = chat.key }
        rule.waitForIdle()
        rule.onNodeWithTag("sidebar-header-main").assert(!isSelected())
    }

    @Test fun navGridWithOnlyMoreRendersCenteredTileAggregatesBadgesAndKeepsSettingsReachable() {
        var settingsOpened = 0
        var moreExpanded by mutableStateOf(false)
        var iconMode by mutableStateOf(SidebarIconMode.Monochrome)
        val hideAll = SidebarPrefs(hidden = listOf("inbox", "todos", "machines", "settings", "p:ext/dash"))
        val pages = listOf(
            NavItem("machines", "电脑", PersonaIcons.machine, badge = 1),
            NavItem("extension:ext/dash", "仪表盘", PersonaIcons.skills),
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, darkTheme = true, reduceMotion = true) {
                Box(Modifier.testTag("grid-host").width(320.dp).height(600.dp).background(PersonaTheme.palette.background)) {
                    val entries = buildSidebarPageEntries(
                        onInbox = {}, inboxCount = 2,
                        showTodos = true, onTodos = {}, todoCount = 0,
                        showSchedule = false, showKnowledge = false,
                        onHealth = null, onInfo = {},
                        pages = pages, onPage = {},
                        shadedPlace = null,
                        onSettings = { settingsOpened++ },
                        settingsDot = true,
                    )
                    LazyColumn {
                        sidebarNavGridSections(
                            entries = entries,
                            prefs = hideAll,
                            moreExpanded = moreExpanded,
                            iconMode = iconMode,
                            sidebarEnabled = listOf("inbox", "todos", "machines", "p:ext/dash", "settings"),
                            onToggleMore = { moreExpanded = !moreExpanded },
                        )
                    }
                }
            }
        }
        // Only More tile is shown in the grid, carrying the aggregated badge count (2 + 1 = 3).
        rule.onAllNodesWithText("页面").assertCountEquals(0)
        rule.onNodeWithTag("sidebar-more-toggle").assertExists()
        rule.onNodeWithText("3").assertExists()
        rule.onAllNodesWithTag("sidebar-more-item-settings").assertCountEquals(0)

        // Expanding More reveals hidden pages including Settings.
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.onNodeWithTag("sidebar-more-item-settings").assertExists().performClick()
        assertEquals(1, settingsOpened)

        // Switching Monochrome -> Colored tints built-in page icons in NavGrid / expanded More.
        val mono = rule.onNodeWithTag("grid-host").captureToImage().asAndroidBitmap()
        rule.runOnIdle { iconMode = SidebarIconMode.Colored }
        rule.waitForIdle()
        val colored = rule.onNodeWithTag("grid-host").captureToImage().asAndroidBitmap()
        assertFalse("Colored mode must tint sidebar page icons", mono.sameAs(colored))
    }

    @Test fun navGridKeepsExtensionPagesAndCustomGroupsCleanBelowGrid() {
        val prefs = SidebarPrefs(
            groups = listOf(SidebarPageGroup("u:work", "工作"), SidebarPageGroup("")),
            assign = mapOf("machines" to "u:work"),
            shown = listOf("inbox", "p:ext/solo", "machines"),
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Board, darkTheme = false, reduceMotion = true) {
                Box(Modifier.width(340.dp).height(700.dp).background(PersonaTheme.palette.background)) {
                    val entries = buildSidebarPageEntries(
                        onInbox = {}, inboxCount = 0,
                        showTodos = false, onTodos = null, todoCount = 0,
                        showSchedule = false, showKnowledge = false,
                        onHealth = null, onInfo = {},
                        pages = listOf(
                            NavItem("machines", "电脑", PersonaIcons.machine),
                            NavItem("extension:ext/solo", "独立扩展", PersonaIcons.skills),
                        ),
                        onPage = {},
                        shadedPlace = null,
                        onSettings = {},
                    )
                    LazyColumn {
                        sidebarNavGridSections(
                            entries = entries,
                            prefs = prefs,
                            moreExpanded = false,
                            sidebarEnabled = listOf("inbox", "machines", "p:ext/solo", "settings"),
                            onToggleMore = {},
                        )
                    }
                }
            }
        }
        rule.onNodeWithTag("sidebar-nav-grid-inbox").assertExists()
        rule.onNodeWithTag("sidebar-more-toggle").assertExists()
        rule.onNodeWithText("独立扩展").assertExists()
        rule.onNodeWithText("工作").assertExists()
        rule.onNodeWithText("电脑").assertExists()
    }

    @Test fun narrowPersonaChatsHeaderFoldsPersistsShowsSummaryAndWideMergedKeepFooter() {
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle")
        val lead = Session(machineId = "hub", sessionId = "l1", title = "增长方向", status = "working")
        val unread = Session(machineId = "hub", sessionId = "u1", title = "未读对话", status = "done", state = "unread")
        val groups = ConversationGroups(
            main = main,
            directions = listOf(lead),
            others = listOf(unread),
            recent = listOf(unread),
            names = mapOf("l1" to "增长方向"),
            counts = mapOf("l1" to LeaderCounts(running = true, needsYou = 2)),
        )
        var fullWindowSearch by mutableStateOf(false)
        var active by mutableStateOf<SessionKey?>(main.key)
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, darkTheme = true, reduceMotion = true) {
                Box(Modifier.width(340.dp).height(1000.dp).background(PersonaTheme.palette.background)) {
                    AssistantDrawer(
                        query = "",
                        onQuery = {},
                        groups = groups,
                        active = active,
                        hasMain = true,
                        onEnd = null,
                        onMain = {},
                        onOpen = {},
                        onInfo = {},
                        onNew = {},
                        onSettings = {},
                        onInbox = {},
                        fullWindowSearch = fullWindowSearch,
                    )
                }
            }
        }
        rule.onNodeWithText("增长方向").assertExists()
        rule.onNodeWithText("未读对话").assertExists()
        // Folding "Persona 对话" hides rows, persists in SidebarFoldStore, and shows working/needsYou/unread summary.
        rule.onNodeWithTag("sidebar-chats-heading").performClick()
        rule.waitForIdle()
        assertTrue(SidebarFoldStore(context).chatsFolded)
        rule.onNodeWithText("增长方向").assertDoesNotExist()
        rule.onNodeWithText("未读对话").assertDoesNotExist()
        rule.onNodeWithTag("sidebar-chats-folded-summary").assertExists()
        rule.onNodeWithContentDescription("加载中").assertExists()
        rule.onNodeWithText("2").assertExists()
        rule.onNodeWithText("1").assertExists()

        // Selecting a chat inside Persona Chats temporarily opens the section so the active chat stays visible.
        rule.runOnIdle { active = unread.key }
        rule.waitForIdle()
        rule.onNodeWithText("未读对话").assertExists()

        // Switching back to main re-applies the stored fold; tapping the heading again reopens and persists false.
        rule.runOnIdle { active = main.key }
        rule.waitForIdle()
        rule.onNodeWithText("未读对话").assertDoesNotExist()
        rule.onNodeWithTag("sidebar-chats-heading").performClick()
        rule.waitForIdle()
        assertFalse(SidebarFoldStore(context).chatsFolded)
        rule.onNodeWithText("增长方向").assertExists()

        // Wide column (fullWindowSearch = true) retains the bottom New chat button and vertical list layout.
        rule.runOnIdle { fullWindowSearch = true }
        rule.waitForIdle()
        rule.onNodeWithText("新对话").assertExists()
        rule.onNodeWithContentDescription("设置").assertExists()
    }

    @Test fun narrowSearchHittingOnlyMainShowsMainWithoutNoMatchEmptyState() {
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle")
        val hit = AssistantSearchHit(itemId = "m1", snippet = "前面的话青石巷后面还有一句", ranges = listOf(listOf(4, 7)))
        var found by mutableStateOf<List<FoundChat>>(listOf(FoundChat(main, hit)))
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = true, reduceMotion = true) {
                Box(Modifier.width(340.dp).height(900.dp).background(PersonaTheme.palette.background)) {
                    AssistantDrawer(
                        query = "青石巷",
                        onQuery = {},
                        groups = ConversationGroups(main, emptyList(), emptyList()),
                        active = null,
                        hasMain = true,
                        onEnd = null,
                        onMain = {},
                        onOpen = {},
                        onInfo = {},
                        onNew = {},
                        onSettings = {},
                        found = found,
                    )
                }
            }
        }
        rule.onNodeWithText("主对话").assertExists()
        rule.onAllNodesWithText("青石巷", substring = true).assertCountEquals(2)
        rule.onAllNodesWithText("没有找到匹配的对话").assertCountEquals(0)

        // When neither main nor any other chat matches, the empty state still shows.
        rule.runOnIdle { found = emptyList() }
        rule.waitForIdle()
        rule.onNodeWithText("没有找到匹配的对话").assertExists()
    }

    @Test fun narrowSearchIconExitsArrangeModeAndShowsInlineSearch() {
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle")
        val chats = listOf(
            Session(machineId = "hub", sessionId = "a", title = "甲", status = "idle"),
            Session(machineId = "hub", sessionId = "b", title = "乙", status = "idle"),
        )
        val controller = ConversationArranger(prepare = { {} }, write = { it })
        runBlocking { controller.start(listOf("a", "b")) }
        var query by mutableStateOf("")
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, darkTheme = true, reduceMotion = true) {
                Box(Modifier.width(340.dp).height(900.dp).background(PersonaTheme.palette.background)) {
                    AssistantDrawer(
                        query = query,
                        onQuery = { query = it },
                        groups = ConversationGroups(main, emptyList(), chats, recent = chats),
                        active = null,
                        hasMain = true,
                        onEnd = null,
                        onMain = {},
                        onOpen = {},
                        onInfo = {},
                        onNew = {},
                        onSettings = {},
                        arranger = controller,
                    )
                }
            }
        }
        rule.onNodeWithTag("conversation-arrange-done").assertExists()
        rule.onAllNodesWithTag("sidebar-inline-search").assertCountEquals(0)

        // Tapping header search exits arrange mode and immediately shows the inline search field.
        rule.onNodeWithTag("sidebar-header-search").performClick()
        rule.waitForIdle()
        assertFalse(controller.ui.value.arranging)
        rule.onAllNodesWithTag("conversation-arrange-done").assertCountEquals(0)
        rule.onNodeWithTag("sidebar-inline-search").assertExists()
    }

    @Test fun narrowChatsFoldAllowsManualCollapseOnActiveChatRespectsShadeAndIgnoresForceOpenToggle() {
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle")
        val chat = Session(machineId = "hub", sessionId = "c1", title = "周报整理", status = "done", state = "unread")
        val groups = ConversationGroups(main, emptyList(), listOf(chat), recent = listOf(chat))
        var active by mutableStateOf<SessionKey?>(chat.key)
        var shadedPlace by mutableStateOf<String?>(null)
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = true, reduceMotion = true) {
                Box(Modifier.width(340.dp).height(900.dp).background(PersonaTheme.palette.background)) {
                    AssistantDrawer(
                        query = "",
                        onQuery = {},
                        groups = groups,
                        active = active,
                        hasMain = true,
                        onEnd = null,
                        onMain = {},
                        onOpen = {},
                        onInfo = {},
                        onNew = {},
                        onSettings = {},
                        shadedPlace = shadedPlace,
                    )
                }
            }
        }
        // Initially open while viewing the active non-main chat; manual tap MUST fold it and persist true.
        rule.onNodeWithText("周报整理").assertExists()
        rule.onNodeWithTag("sidebar-chats-heading").performClick()
        rule.waitForIdle()
        assertTrue(SidebarFoldStore(context).chatsFolded)
        rule.onNodeWithText("周报整理").assertDoesNotExist()
        rule.onNodeWithTag("sidebar-chats-folded-summary").assertExists()

        // Switching to main then back to the non-main chat edge-triggers heldOpen without overwriting chatsFolded.
        rule.runOnIdle { active = main.key }
        rule.waitForIdle()
        rule.onNodeWithText("周报整理").assertDoesNotExist()
        rule.runOnIdle { active = chat.key }
        rule.waitForIdle()
        assertTrue(SidebarFoldStore(context).chatsFolded)
        rule.onNodeWithText("周报整理").assertExists()

        // Navigating to a place page (Inbox) with stale active sets shadeConversations=false -> stored fold applies.
        rule.runOnIdle { shadedPlace = AssistantSidebarShade.Inbox }
        rule.waitForIdle()
        rule.onNodeWithText("周报整理").assertDoesNotExist()

        // While inline search forces the section open, tapping the heading does not flip persisted chatsFolded.
        rule.onNodeWithTag("sidebar-header-search").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("周报整理").assertExists()
        rule.onNodeWithTag("sidebar-chats-heading").performClick()
        rule.waitForIdle()
        assertTrue(SidebarFoldStore(context).chatsFolded)
        rule.onNodeWithText("周报整理").assertExists()
    }

    @Test fun wideDrawerDoesNotDuplicateSettingsBadgeOrDotOnMoreAndSettingsRows() {
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle")
        val chat = Session(machineId = "hub", sessionId = "c1", title = "日常对话", status = "idle")
        var fullWindowSearch by mutableStateOf(true)
        var settingsCount by mutableStateOf(4)
        var settingsDot by mutableStateOf(false)
        var settingsBadge by mutableStateOf<String?>(null)
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, darkTheme = true, reduceMotion = true) {
                Box(Modifier.width(340.dp).height(900.dp).background(PersonaTheme.palette.background)) {
                    AssistantDrawer(
                        query = "",
                        onQuery = {},
                        groups = ConversationGroups(main, emptyList(), listOf(chat), recent = listOf(chat)),
                        active = main.key,
                        hasMain = true,
                        onEnd = null,
                        onMain = {},
                        onOpen = {},
                        onInfo = {},
                        onNew = {},
                        onSettings = {},
                        settingsCount = settingsCount,
                        settingsDot = settingsDot,
                        settingsBadge = settingsBadge,
                        fullWindowSearch = fullWindowSearch,
                        navigation = SidebarNavigationState(sidebarEnabled = listOf("settings")),
                    )
                }
            }
        }
        // Wide mode keeps the footer Settings gear badge, so collapsed More and expanded Settings must not duplicate "4".
        rule.onAllNodesWithText("4").assertCountEquals(1)
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("sidebar-more-item-settings").assertExists()
        rule.onAllNodesWithText("4").assertCountEquals(1)

        // Wide mode with settingsDot or settingsBadge must not duplicate a dot on Settings or collapsed More.
        rule.runOnIdle {
            settingsCount = 0
            settingsDot = true
            settingsBadge = "New"
        }
        rule.waitForIdle()
        rule.onAllNodesWithTag("sidebar-page-dot-settings", useUnmergedTree = true).assertCountEquals(0)
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.waitForIdle()
        rule.onAllNodesWithTag("sidebar-more-dot", useUnmergedTree = true).assertCountEquals(0)

        // Narrow drawer also has the host-protected footer Settings gear (#44500), so badges live once on the footer
        // gear and are never duplicated on the optional sidebar Settings row or More tile.
        rule.runOnIdle { fullWindowSearch = false }
        rule.waitForIdle()
        rule.onNodeWithTag("sidebar-footer-settings").assertExists()
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.waitForIdle()
        rule.onAllNodesWithTag("sidebar-page-dot-settings", useUnmergedTree = true).assertCountEquals(0)

        rule.runOnIdle {
            settingsDot = false
            settingsBadge = null
            settingsCount = 4
        }
        rule.waitForIdle()
        rule.onAllNodesWithText("4").assertCountEquals(1)
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.waitForIdle()
        rule.onAllNodesWithText("4").assertCountEquals(1)
    }

    @Test fun narrowDrawerDefaultHiddenBuiltInsStillKeepSettingsReachableViaFooter() {
        var settingsOpened = 0
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle")
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = true, reduceMotion = true) {
                Box(Modifier.width(340.dp).height(900.dp).background(PersonaTheme.palette.background)) {
                    AssistantDrawer(
                        query = "",
                        onQuery = {},
                        groups = ConversationGroups(main, emptyList(), emptyList()),
                        active = main.key,
                        hasMain = true,
                        onEnd = null,
                        onMain = {},
                        onOpen = {},
                        onInfo = {},
                        onNew = {},
                        onSettings = { settingsOpened++ },
                        onInbox = {},
                        onTodos = {},
                        navigation = SidebarNavigationState(),
                    )
                }
            }
        }
        // All built-in pages (including the sidebar Settings row) are hidden by default: no NavGrid or More tile.
        rule.onAllNodesWithTag("sidebar-nav-grid").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-more-toggle").assertCountEquals(0)
        // Host-protected Settings footer entry remains directly reachable.
        rule.onNodeWithTag("sidebar-footer-settings").assertExists().performClick()
        assertEquals(1, settingsOpened)
    }

    @Test fun compactConversationDotStatusRespectsShowStateAndPrioritizesOwnState() {
        // Real conversation: NeedsYou > Unread > Working/child-working > Idle
        assertEquals(Status.NeedsYou, compactConversationDotStatus(Status.NeedsYou, working = true, showState = true))
        assertEquals(Status.Unread, compactConversationDotStatus(Status.Unread, working = true, showState = true))
        assertEquals(Status.Working, compactConversationDotStatus(Status.Working, working = false, showState = true))
        assertEquals(Status.Working, compactConversationDotStatus(Status.Idle, working = true, showState = true))
        assertEquals(Status.Error, compactConversationDotStatus(Status.Error, working = false, showState = true))
        assertEquals(Status.Idle, compactConversationDotStatus(Status.Idle, working = false, showState = true))
        assertEquals(Status.Idle, compactConversationDotStatus(Status.Offline, working = false, showState = true))
        // External direction (showState = false): never fabricates own state, only spins on tree activity.
        assertEquals(Status.Working, compactConversationDotStatus(Status.NeedsYou, working = true, showState = false))
        assertEquals(Status.Idle, compactConversationDotStatus(Status.NeedsYou, working = false, showState = false))
        assertEquals(Status.Idle, compactConversationDotStatus(Status.Unread, working = false, showState = false))
        assertEquals(Status.Idle, compactConversationDotStatus(Status.Working, working = false, showState = false))
    }

    @Test fun narrowDrawerRendersCompactSingleLineTreeRowsAndRecentInfoHeadingAcrossStyles() {
        val now = Instant.now()
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle", updatedAt = now.minusSeconds(60).toString())
        val leadExpandable = Session(
            machineId = "hub", sessionId = "p1", title = "Persona 研发", origin = "spawned",
            status = "idle", state = "unread", updatedAt = now.minusSeconds(120).toString(),
            lastText = "这段预览只应在长按菜单里显示，不在单行里占高度。",
        )
        val leadLeaf = Session(
            machineId = "hub", sessionId = "p2", title = "SingScale", origin = "spawned",
            status = "idle", updatedAt = now.minusSeconds(86_400).toString(),
            lastText = "第二条常驻的预览正文。",
        )
        val recentUnread1 = Session(
            machineId = "hub", sessionId = "r1", title = "1130 | 研究 | 查圣诞礼物",
            status = "idle", state = "unread", updatedAt = now.minusSeconds(2 * 86_400).toString(),
            lastText = "最近对话预览正文不应该直接渲染在列表中。",
            tags = listOf("调研"),
        )
        val recentUnread2 = Session(
            machineId = "hub", sessionId = "r2", title = "1130 | 探索 | 查圣诞机票",
            status = "idle", state = "unread", updatedAt = now.minusSeconds(3 * 86_400).toString(),
        )
        val recentSeen = Session(
            machineId = "hub", sessionId = "r3", title = "1130 | 探索 | 查询信诺方案",
            status = "idle", updatedAt = now.minusSeconds(4 * 86_400).toString(),
        )
        val tree = DirectionTree(listOf(
            Direction(
                id = "p1", name = "Persona 研发",
                counts = DirectionCounts(working = 1),
                tasks = listOf(
                    DirectionTask("t1", "对齐窄屏单行树", DirectionTaskState.Working, listOf(
                        DirectionAgent("hub", "a1", title = "Compose Worker", state = "working"),
                    )),
                ),
            ),
        ))
        val groups = ConversationGroups(
            main = main,
            directions = listOf(leadExpandable, leadLeaf),
            others = listOf(recentUnread1, recentUnread2, recentSeen),
            recent = listOf(recentUnread1, recentUnread2, recentSeen),
            names = mapOf("p1" to "Persona 研发", "p2" to "SingScale"),
            tree = tree,
        )
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(true)
        var fullWindowSearch by mutableStateOf(false)
        var found by mutableStateOf<List<FoundChat>?>(null)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeDrawer provides (style == AppStyle.Glass)) {
                    Box(Modifier.testTag("shot").width(360.dp).height(880.dp).background(PersonaTheme.palette.background)) {
                        AssistantDrawer(
                            query = if (found != null) "预览" else "",
                            onQuery = {},
                            groups = groups,
                            active = recentSeen.key,
                            hasMain = true,
                            onEnd = {},
                            onMain = {},
                            onOpen = {},
                            onInfo = {},
                            onNew = {},
                            onSettings = {},
                            onArchive = {},
                            onCopy = {},
                            fullWindowSearch = fullWindowSearch,
                            found = found,
                            switcher = { head, trailing, _ ->
                                JAssistantSwitcherHeader(
                                    name = "助手",
                                    status = "在线",
                                    expanded = false,
                                    onClick = {},
                                    modifier = head,
                                    avatar = {},
                                    trailing = trailing,
                                )
                            },
                        )
                    }
                }
            }
        }

        val outDir = File(System.getProperty("persona.shots") ?: "build/narrow-a2-shots").also { it.mkdirs() }
        for (s in AppStyle.entries) {
            for (d in listOf(true, false)) {
                rule.runOnIdle { style = s; dark = d }
                rule.waitForIdle()
                // No normal-mode lastText preview or StatusLabel in narrow compact rows across Glass, Brief, and Board.
                rule.onAllNodesWithText("这段预览只应在长按菜单里显示，不在单行里占高度。").assertCountEquals(0)
                rule.onAllNodesWithText("最近对话预览正文不应该直接渲染在列表中。").assertCountEquals(0)
                rule.onAllNodesWithText("已看").assertCountEquals(0)
                rule.onAllNodesWithText("完成未看").assertCountEquals(0)
                // Tag chip still shows on tagged conversation row.
                rule.onNodeWithText("调研").assertExists()
                // Expandable and leaf Pinned rows align horizontally at the exact same surface left edge.
                val expandableBounds = rule.onNodeWithTag("sidebar-compact-row-${leadExpandable.key.path}").fetchSemanticsNode().boundsInRoot
                val leafBounds = rule.onNodeWithTag("sidebar-compact-row-${leadLeaf.key.path}").fetchSemanticsNode().boundsInRoot
                assertEquals("Pinned rows align status dots vertically in $s", expandableBounds.left, leafBounds.left, 1f)
                // Leading tree disclosure sits left of the expandable Pinned row surface.
                val disclosureBounds = rule.onNodeWithContentDescription("Persona 研发 的待办").fetchSemanticsNode().boundsInRoot
                assertTrue("Disclosure sits left of row in $s", disclosureBounds.right <= expandableBounds.left + 2f)
                // Subheadings are indented relative to Persona 对话.
                val chatsHeadLeft = rule.onNodeWithTag("sidebar-chats-heading").fetchSemanticsNode().boundsInRoot.left
                val pinnedHeadLeft = rule.onNodeWithTag("sidebar-directions-heading").fetchSemanticsNode().boundsInRoot.left
                val recentHeadLeft = rule.onNodeWithTag("sidebar-recent-heading").fetchSemanticsNode().boundsInRoot.left
                assertTrue("Pinned subheading indented in $s", pinnedHeadLeft > chatsHeadLeft)
                assertTrue("Recent subheading indented in $s", recentHeadLeft > chatsHeadLeft)
                // Active row exposes selected semantics.
                rule.onNodeWithText("1130 | 探索 | 查询信诺方案").assertIsSelected()

                val bmp = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                File(outDir, "narrow-a2-${s.name.lowercase()}-${if (d) "dark" else "light"}.png").outputStream().use {
                    bmp.compress(android.graphics.Bitmap.CompressFormat.PNG, 100, it)
                }
            }
        }

        // Long-press and ⋯ menu still show the full lastText preview in JActionSheet.
        rule.runOnIdle { style = AppStyle.Brief; dark = true }
        rule.waitForIdle()
        rule.onAllNodesWithContentDescription("对话操作")[0].performClick()
        rule.onNodeWithText("这段预览只应在长按菜单里显示，不在单行里占高度。").assertExists()
        rule.onNodeWithText("复制会话 ID").performClick()

        // Leading tree disclosure expands flat task & Agent rows without breaking layout.
        rule.onNodeWithContentDescription("Persona 研发 的待办").performClick()
        rule.onNodeWithText("对齐窄屏单行树").assertExists()
        rule.onNodeWithContentDescription("对齐窄屏单行树 的 Agent").performClick()
        rule.onNodeWithText("Compose Worker").assertExists()
        rule.onNodeWithContentDescription("Persona 研发 的待办").performClick()
        rule.onNodeWithText("对齐窄屏单行树").assertDoesNotExist()

        // Recent ⓘ info button opens lightweight dialog with Web recent_chats_help text and closes cleanly.
        rule.onNodeWithTag("sidebar-recent-info").performClick()
        rule.onNode(
            hasText("按最近活跃时间排列。主对话、置顶与已归档对话，以及定时任务与后台工作产生的对话不在此处显示。") and hasAnyAncestor(isDialog()),
        ).assertExists()
        rule.onNode(hasText("关闭") and hasAnyAncestor(isDialog())).performClick()
        rule.onAllNodesWithText("按最近活跃时间排列。", substring = true).assertCountEquals(0)

        // Folding Recent (even while recentSeen is active!) hides rows and shows unread tally (2).
        rule.onNodeWithTag("sidebar-recent-heading").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("1130 | 探索 | 查询信诺方案").assertDoesNotExist()
        rule.onNodeWithTag("sidebar-recent-unread-tally").assertExists()
        rule.onNodeWithText("2").assertExists()
        // Reopening Recent hides the tally and restores rows.
        rule.onNodeWithTag("sidebar-recent-heading").performClick()
        rule.waitForIdle()
        rule.onAllNodesWithTag("sidebar-recent-unread-tally").assertCountEquals(0)
        rule.onNodeWithText("1130 | 探索 | 查询信诺方案").assertExists()

        // Search hit renders the highlighted match snippet on the conditional second line.
        val hit = AssistantSearchHit(itemId = "m1", snippet = "搜索命中关键词片段", ranges = listOf(listOf(4, 7)))
        rule.runOnIdle { found = listOf(FoundChat(leadExpandable, hit)) }
        rule.waitForIdle()
        rule.onNodeWithText("搜索命中关键词片段").assertExists()

        // Wide mode (fullWindowSearch = true) stays untouched: restores JSectionHeader & Brief multi-line preview.
        rule.runOnIdle { found = null; fullWindowSearch = true }
        rule.waitForIdle()
        rule.onAllNodesWithTag("sidebar-recent-info").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-compact-row-${leadExpandable.key.path}").assertCountEquals(0)
        rule.onNodeWithText("这段预览只应在长按菜单里显示，不在单行里占高度。").assertExists()
    }
}
