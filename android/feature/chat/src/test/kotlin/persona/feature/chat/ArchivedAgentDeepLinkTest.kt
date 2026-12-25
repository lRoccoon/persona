package persona.feature.chat

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.ArchiveSource
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionInfo
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionLinkLookup
import persona.core.contracts.api.AgentArchives
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.navigation.MessageJumps
import java.io.File

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class ArchivedAgentDeepLinkTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    @Test fun resolvesFullAndShortPrefixArchivedDeepLinksAndRetargetsMessageJump() = runBlocking {
        val archived = Session(
            machineId = "mac-1",
            sessionId = "arch1234-5678-90ab-cdef-000000000001",
            title = "Quarterly release audit",
            archived = true,
            foldedUnder = "parent-live",
            archiveSource = ArchiveSource(kind = "task_retired", todoId = "todo_7"),
        )
        // Full ID lookup resolves archived row directly without redirecting to parent.
        val exact = resolveChildSessionHome(
            key = archived.key,
            rows = emptyList(),
            connected = true,
        ) { target -> if (target == archived.key) SessionLinkLookup(archived) else null }
        assertEquals(archived.key, exact.key)
        assertEquals(listOf(archived), exact.rows)

        // Short prefix resolves via archived list and retargets any pending MessageJump.
        MessageJumps.request("mac-1", "arch1234", "item-99")
        val shortResolved = resolveChildSessionHome(
            key = SessionKey("mac-1", "arch1234"),
            rows = emptyList(),
            connected = true,
            listArchived = { machine -> if (machine == "mac-1") listOf(archived) else emptyList() },
        ) { SessionLinkLookup(confirmedMissing = true) }
        assertEquals(archived.key, shortResolved.key)
        assertEquals(listOf(archived), shortResolved.rows)
        assertEquals("item-99", MessageJumps.take("mac-1", archived.sessionId))

        // Ambiguous short prefix refuses to guess.
        val second = archived.copy(sessionId = "arch1234-ffff-0000-0000-000000000002")
        val ambiguous = resolveChildSessionHome(
            key = SessionKey("mac-1", "arch1234"),
            rows = emptyList(),
            connected = true,
            listArchived = { listOf(archived, second) },
        ) { SessionLinkLookup(confirmedMissing = true) }
        assertEquals(SessionKey("mac-1", "arch1234"), ambiguous.key)
        assertTrue(ambiguous.rows.isEmpty())
    }

    @Test fun overviewRowsIncludeArchiveSourceAndReason() {
        val session = Session(
            machineId = "mac-1",
            sessionId = "arch-1",
            title = "Archived audit",
            archived = true,
            archiveSource = ArchiveSource(kind = "user", action = "archive_close", client = "ios-app", device = "Phone", reason = "Done"),
        )
        val rows = overviewEnvironmentRows(
            res = rule.activity.resources,
            session = session,
            machine = Machine("mac-1", "MacBook Pro", online = true),
            info = SessionInfo(sessionId = "arch-1", archived = true, archiveSource = session.archiveSource),
        )
        assertEquals("Archive source", rows[0].label)
        assertEquals("Closed and archived manually · iOS · Phone", rows[0].value)
        assertEquals("Archive reason", rows[1].label)
        assertEquals("Done", rows[1].value)
    }

    @Test fun archivedNoticeShowsLocalizedOriginAndRestoresSession() {
        val session = Session(
            machineId = "mac-1",
            sessionId = "arch-1",
            title = "Archived release audit",
            archived = true,
            archiveSource = ArchiveSource(kind = "user", action = "archive_close", client = "ios-app", device = "Phone"),
        )
        var restoredKey: SessionKey? = null
        var restoreDoneCount = 0
        val archives = object : AgentArchives {
            override val supported = true
            override suspend fun list() = listOf(session)
            override suspend fun archive(key: SessionKey) = Unit
            override suspend fun restore(key: SessionKey) { restoredKey = key }
        }
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark, style = AppStyle.Glass) {
                Box(Modifier.width(360.dp).background(PersonaTheme.palette.background).testTag("notice-shot")) {
                    ArchivedAgentFooterNotice(
                        session = session,
                        archives = archives,
                        onRestoreDone = { restoreDoneCount++ },
                        onNotice = { _, _ -> },
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
            }
        }
        rule.onNodeWithTag("archived-agent-notice").assertIsDisplayed()
        rule.onNodeWithText("Archived").assertIsDisplayed()
        rule.onNodeWithText("Closed and archived manually · iOS · Phone").assertIsDisplayed()
        saveShot("chat-archived-notice-en-light")
        rule.runOnIdle { dark = true }
        rule.waitForIdle()
        saveShot("chat-archived-notice-en-dark")

        rule.onNodeWithText("Restore").performClick()
        rule.waitForIdle()
        assertEquals(session.key, restoredKey)
        assertEquals(1, restoreDoneCount)
    }

    private fun saveShot(name: String) {
        val dirPath = (System.getProperty("persona.shots") ?: System.getenv("PERSONA_SHOTS"))?.takeIf(String::isNotBlank) ?: return
        val dir = File(dirPath).also { it.mkdirs() }
        val bitmap = rule.onNodeWithTag("notice-shot").captureToImage().asAndroidBitmap()
        File(dir, "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }
}
