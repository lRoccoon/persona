package persona.core.domain.navigation

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.NavigationWire
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.api.canEditSidebarVisibilityV2
import persona.core.contracts.api.canOmitSidebarPage
import java.io.File

/**
 * Replays the shared cross-client navigation visibility fixtures:
 * - `spec/fixtures/navigation/sidebar-default-hidden.json` (#44362 / #44500)
 * - `spec/fixtures/ui-placements/behavior.json` (`sidebar` section)
 */
class SidebarVisibilityFixtureTest {
    private data class CatalogItem(
        val key: String,
        val group: SidebarPageGroup? = null,
    )

    private fun fixtureFile(relative: String): File {
        val fromProp = System.getProperty("persona.repo.root")?.let { File(it, relative) }
        if (fromProp != null && fromProp.isFile) return fromProp
        var dir: File? = File(".").absoluteFile
        while (dir != null) {
            val candidate = File(dir, relative)
            if (candidate.isFile) return candidate
            dir = dir.parentFile
        }
        error("Could not locate $relative from ${File(".").absolutePath}")
    }

    private fun JsonArray.stringList(): List<String> = map { it.jsonPrimitive.content }

    @Test fun replaysSidebarDefaultHiddenFixture() {
        val root = JsonCodec.parseToJsonElement(
            fixtureFile("spec/fixtures/navigation/sidebar-default-hidden.json").readText(),
        ).jsonObject

        val capability = root["capability"]!!.jsonPrimitive.content
        assertEquals("navigation_sidebar_visibility_v2", capability)
        assertTrue(Hello(features = listOf(capability)).canEditSidebarVisibilityV2())
        assertFalse(Hello(features = listOf(capability), readOnly = true).canEditSidebarVisibilityV2())

        val cases = root["cases"]!!.jsonArray
        assertTrue("Expected non-empty fixture cases", cases.isNotEmpty())
        for (caseElement in cases) {
            val caseObj = caseElement.jsonObject
            val name = caseObj["name"]!!.jsonPrimitive.content
            val input = (caseObj["input"] as? JsonObject) ?: caseObj
            val catalog = input["catalog"]!!.jsonArray.map { entry ->
                val obj = entry.jsonObject
                val group = (obj["group"] as? JsonObject)?.let { g ->
                    SidebarPageGroup(
                        id = g["id"]!!.jsonPrimitive.content,
                        title = (g["title"] as? JsonPrimitive)?.content,
                    )
                }
                CatalogItem(key = obj["k"]!!.jsonPrimitive.content, group = group)
            }
            val record = NavigationWire.decode(input["record"]!!.jsonObject.toString())
            val expected = caseObj["expected"]!!.jsonObject
            val expectedShown = expected["shown"]!!.jsonArray.stringList()
            val expectedMore = expected["more"]!!.jsonArray.stringList()
            val expectedVisible = expected["visible_keys"]!!.jsonArray.stringList()

            val arranged = arrangeSidebarSections(
                pages = catalog,
                prefs = record.pages ?: SidebarPrefs.Empty,
                keyOf = { it.key },
                groupOf = { it.group },
                sidebarOmitted = record.sidebarOmitted.orEmpty(),
                sidebarEnabled = record.sidebarEnabled.orEmpty(),
            )
            val actualShown = arranged.sections.flatMap { it.pages }.map { it.key }
            val actualMore = arranged.more.map { it.key }
            val actualVisible = actualShown + actualMore

            assertEquals("$name: shown mismatch", expectedShown, actualShown)
            assertEquals("$name: more mismatch", expectedMore, actualMore)
            assertEquals("$name: visible_keys mismatch", expectedVisible, actualVisible)
        }
    }

    @Test fun replaysUiPlacementsBehaviorSidebarFixture() {
        val root = JsonCodec.parseToJsonElement(
            fixtureFile("spec/fixtures/ui-placements/behavior.json").readText(),
        ).jsonObject
        val sidebar = root["sidebar"]!!.jsonObject

        val settingsOmittable = sidebar["settings_omittable"]!!.jsonPrimitive.boolean
        assertTrue(settingsOmittable)
        assertTrue(canOmitSidebarPage(SIDEBAR_SETTINGS_PAGE))

        val initial = NavigationWire.decode(sidebar["initial"]!!.jsonObject.toString())
        val legacy = NavigationWire.decode(sidebar["legacy"]!!.jsonObject.toString())
        val expected = NavigationWire.decode(sidebar["expected"]!!.jsonObject.toString())

        // Legacy pages-only PUT must never carry or drop sidebar_omitted / sidebar_enabled.
        val legacyEncoded = JsonCodec.parseToJsonElement(
            NavigationWire.encodePagesUpdate(requireNotNull(legacy.pages)),
        ).jsonObject
        assertEquals(setOf("pages"), legacyEncoded.keys)
        assertFalse("sidebar_omitted" in legacyEncoded)
        assertFalse("sidebar_enabled" in legacyEncoded)

        // Expected record projects to the exact shown/more split defined by the fixture.
        assertEquals(initial.sidebarOmitted, expected.sidebarOmitted)
        assertEquals(initial.sidebarEnabled, expected.sidebarEnabled)
        val catalog = listOf("home", "inbox", "kb", "settings").map { CatalogItem(it) }
        val arranged = arrangeSidebarSections(
            pages = catalog,
            prefs = requireNotNull(expected.pages),
            keyOf = { it.key },
            groupOf = { it.group },
            sidebarOmitted = expected.sidebarOmitted.orEmpty(),
            sidebarEnabled = expected.sidebarEnabled.orEmpty(),
        )
        assertEquals(
            sidebar["shown"]!!.jsonArray.stringList(),
            arranged.sections.flatMap { it.pages }.map { it.key },
        )
        assertEquals(
            sidebar["more"]!!.jsonArray.stringList(),
            arranged.more.map { it.key },
        )
    }

    @Test
    fun healthExtensionEnabledProjectsOntoNativeHealthKey() {
        assertTrue(isSidebarPageVisible("health", sidebarEnabled = setOf(HEALTH_EXTENSION_PAGE_KEY)))
        assertFalse(
            isSidebarPageVisible(
                "health",
                sidebarEnabled = setOf(HEALTH_EXTENSION_PAGE_KEY),
                sidebarOmitted = setOf(HEALTH_EXTENSION_PAGE_KEY),
            ),
        )
        assertFalse(isSidebarPageVisible("health", sidebarEnabled = emptySet()))
    }
}
