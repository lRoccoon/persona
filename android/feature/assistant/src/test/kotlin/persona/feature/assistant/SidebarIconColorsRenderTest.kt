package persona.feature.assistant

import android.content.Context
import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.AppStyle
import persona.core.designsystem.AppStyleStore
import persona.core.designsystem.JHue
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.LocalHomeDrawer
import persona.core.designsystem.NavItem
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SidebarIconMode
import persona.core.designsystem.hue
import persona.core.designsystem.icons.PersonaIcons
import kotlin.math.abs

/**
 * Rendering verification for opt-in colored sidebar icons (#10822):
 * - Monochrome (unset, explicit, or switched back from Colored) is pixel-identical.
 * - Colored tints unselected built-in pages and valid extension `nav_page.icon_color` entries with `JHue`.
 * - Selected rows, Starred, and extensions without a valid `icon_color` stay pixel-identical to Monochrome.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1600dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SidebarIconColorsRenderTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private fun prefs() = rule.activity.getSharedPreferences("persona-appearance", Context.MODE_PRIVATE)

    @Before
    @After
    fun clearPrefs() {
        prefs().edit().clear().commit()
    }

    @Test fun monochromeDefaultAndRoundTripArePixelIdenticalWhileColoredDiffers() {
        val store = AppStyleStore(rule.activity)
        var provideStore by mutableStateOf(false)
        val extensions = listOf(
            NavItem("messages", "Messages", PersonaIcons.messagesApp),
            NavItem("machines", "Machines", PersonaIcons.server),
            NavItem("starred", "Starred", PersonaIcons.pluginStar),
            NavItem("extension:example-garden/garden", "Garden", PersonaIcons.schedule, iconHue = JHue.of("green")),
            NavItem("extension:example-notes/notes", "Notes", PersonaIcons.document, iconHue = JHue.of(null)),
            NavItem("extension:example-odd/odd", "Odd", PersonaIcons.pluginChart, iconHue = JHue.of("brown")),
        )
        val showAll = SidebarPrefs(
            shown = listOf(
                "inbox", "todos", "routines", "kb", "health",
                "messages", "machines", "starred",
                "p:example-garden/garden", "p:example-notes/notes", "p:example-odd/odd",
                "settings",
            ),
        )
        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides (if (provideStore) store else null)) {
                PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                    CompositionLocalProvider(LocalHomeDrawer provides true) {
                        Box(Modifier.testTag("sidebar-shot").width(320.dp).background(PersonaTheme.palette.background)) {
                            val entries = buildSidebarPageEntries(
                                onInbox = {}, inboxCount = 0,
                                showTodos = true, onTodos = {}, todoCount = 0,
                                showSchedule = true, showKnowledge = true,
                                onHealth = {}, onInfo = {},
                                pages = extensions, onPage = {},
                                shadedPlace = AssistantSidebarShade.Inbox,
                                onSettings = {},
                            )
                            LazyColumn {
                                sidebarPageSections(
                                    entries = entries,
                                    prefs = showAll,
                                    sidebarEnabled = showAll.shown,
                                    drawer = true,
                                    merged = false,
                                    moreExpanded = true,
                                    onToggleMore = {},
                                )
                            }
                        }
                    }
                }
            }
        }
        rule.waitForIdle()
        val baseline = rule.onNodeWithTag("sidebar-shot").captureToImage().asAndroidBitmap()

        rule.runOnIdle { provideStore = true }
        rule.waitForIdle()
        val explicitMonochrome = rule.onNodeWithTag("sidebar-shot").captureToImage().asAndroidBitmap()
        assertTrue("Monochrome default with store must be pixel-identical to no-store baseline", samePixels(baseline, explicitMonochrome))

        rule.runOnIdle { store.setSidebarIconMode(SidebarIconMode.Colored) }
        rule.waitForIdle()
        val colored = rule.onNodeWithTag("sidebar-shot").captureToImage().asAndroidBitmap()
        assertFalse("Colored mode must visibly tint sidebar page icons", samePixels(baseline, colored))

        rule.runOnIdle { store.setSidebarIconMode(SidebarIconMode.Monochrome) }
        rule.waitForIdle()
        val backToMonochrome = rule.onNodeWithTag("sidebar-shot").captureToImage().asAndroidBitmap()
        assertTrue("Switching back to Monochrome must restore pixel-identical rendering", samePixels(baseline, backToMonochrome))
    }

    @Test fun coloredTintsOnlyUnselectedMappedPagesAndRespectsSelectedAndInvalidAcrossStyles() {
        val store = AppStyleStore(rule.activity)
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        lateinit var currentPalette: persona.core.designsystem.PersonaPalette

        val extensions = listOf(
            NavItem("messages", "Messages", PersonaIcons.messagesApp),
            NavItem("machines", "Machines", PersonaIcons.server),
            NavItem("starred", "Starred", PersonaIcons.pluginStar),
            NavItem("extension:example-garden/garden", "Garden", PersonaIcons.schedule, iconHue = JHue.of("green")),
            NavItem("extension:example-alert/alert", "Alert", PersonaIcons.info, iconHue = JHue.of("red")),
            NavItem("extension:example-notes/notes", "Notes", PersonaIcons.document, iconHue = JHue.of(null)),
            NavItem("extension:example-odd/odd", "Odd", PersonaIcons.pluginChart, iconHue = JHue.of("brown")),
            NavItem("extension:example-selected/sel", "SelectedExt", PersonaIcons.schedule, iconHue = JHue.of("purple")),
        )
        // Render all entries inside expanded More so each row receives deterministic tag `sidebar-more-item-<navKey>`.
        val hideAll = SidebarPrefs(
            hidden = listOf(
                "inbox", "todos", "routines", "kb", "health", "settings",
                "messages", "machines", "starred",
                "p:example-garden/garden", "p:example-alert/alert",
                "p:example-notes/notes", "p:example-odd/odd", "p:example-selected/sel",
            ),
        )
        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                    currentPalette = PersonaTheme.palette
                    CompositionLocalProvider(LocalHomeDrawer provides (style == AppStyle.Glass)) {
                        Box(Modifier.width(320.dp).background(PersonaTheme.palette.surfaceOpaque)) {
                            val entries = buildSidebarPageEntries(
                                onInbox = {}, inboxCount = 0,
                                showTodos = true, onTodos = {}, todoCount = 0,
                                showSchedule = true, showKnowledge = true,
                                onHealth = {}, onInfo = {},
                                pages = extensions, onPage = {},
                                // Inbox and SelectedExt are selected (open) rows; they must NOT take colored hues.
                                shadedPlace = AssistantSidebarShade.Inbox,
                                onSettings = {},
                            ).map { entry ->
                                if (entry.navKey == "p:example-selected/sel") entry.copy(selected = true) else entry
                            }
                            LazyColumn {
                                sidebarPageSections(
                                    entries = entries,
                                    prefs = hideAll,
                                    sidebarEnabled = listOf(
                                        "inbox", "todos", "routines", "kb", "health", "settings",
                                        "messages", "machines", "starred",
                                        "p:example-garden/garden", "p:example-alert/alert",
                                        "p:example-notes/notes", "p:example-odd/odd", "p:example-selected/sel",
                                    ),
                                    drawer = style == AppStyle.Glass,
                                    merged = false,
                                    moreExpanded = true,
                                    onToggleMore = {},
                                )
                            }
                        }
                    }
                }
            }
        }

        val expectedColored = mapOf(
            "todos" to JHue.Blue,
            "routines" to JHue.Purple,
            "kb" to JHue.Indigo,
            "health" to JHue.Pink,
            "messages" to JHue.Green,
            "machines" to JHue.Teal,
            "settings" to JHue.Gray,
            "p:example-garden/garden" to JHue.Green,
            "p:example-alert/alert" to JHue.Red,
        )
        val expectedUnchanged = listOf(
            "inbox", // selected built-in row
            "p:example-selected/sel", // selected extension row with valid icon_color
            "starred", // intentionally uncolored built-in entry
            "p:example-notes/notes", // extension without icon_color
            "p:example-odd/odd", // extension with unknown icon_color
        )

        for (s in AppStyle.entries) {
            for (d in listOf(false, true)) {
                rule.runOnIdle {
                    style = s
                    dark = d
                    store.setSidebarIconMode(SidebarIconMode.Monochrome)
                }
                rule.waitForIdle()
                val monoShots = (expectedColored.keys + expectedUnchanged).associateWith { key ->
                    rule.onNodeWithTag("sidebar-more-item-$key").captureToImage().asAndroidBitmap()
                }

                rule.runOnIdle { store.setSidebarIconMode(SidebarIconMode.Colored) }
                rule.waitForIdle()

                for ((key, hue) in expectedColored) {
                    val coloredShot = rule.onNodeWithTag("sidebar-more-item-$key").captureToImage().asAndroidBitmap()
                    val expectedColor = currentPalette.hue(hue).dot
                    assertTrue(
                        "${s.key} dark=$d $key must render expected hue ${hue.name} pixels",
                        containsColor(coloredShot, expectedColor),
                    )
                    if (hue != JHue.Gray) {
                        assertFalse(
                            "${s.key} dark=$d $key must differ from Monochrome under Colored",
                            samePixels(monoShots.getValue(key), coloredShot),
                        )
                    }
                }
                for (key in expectedUnchanged) {
                    val coloredShot = rule.onNodeWithTag("sidebar-more-item-$key").captureToImage().asAndroidBitmap()
                    assertTrue(
                        "${s.key} dark=$d $key must stay pixel-identical to Monochrome",
                        samePixels(monoShots.getValue(key), coloredShot),
                    )
                }
            }
        }
    }

    private fun samePixels(a: Bitmap, b: Bitmap): Boolean {
        if (a.width != b.width || a.height != b.height) return false
        val pa = IntArray(a.width * a.height)
        val pb = IntArray(b.width * b.height)
        a.getPixels(pa, 0, a.width, 0, 0, a.width, a.height)
        b.getPixels(pb, 0, b.width, 0, 0, b.width, b.height)
        return pa.contentEquals(pb)
    }

    private fun containsColor(bitmap: Bitmap, target: Color, tolerance: Int = 18): Boolean {
        val targetArgb = target.toArgb()
        val tr = (targetArgb shr 16) and 0xFF
        val tg = (targetArgb shr 8) and 0xFF
        val tb = targetArgb and 0xFF
        val pixels = IntArray(bitmap.width * bitmap.height)
        bitmap.getPixels(pixels, 0, bitmap.width, 0, 0, bitmap.width, bitmap.height)
        return pixels.any { argb ->
            val r = (argb shr 16) and 0xFF
            val g = (argb shr 8) and 0xFF
            val b = argb and 0xFF
            abs(r - tr) <= tolerance && abs(g - tg) <= tolerance && abs(b - tb) <= tolerance
        }
    }
}
