package persona.feature.inbox

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.LocalRippleConfiguration
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isHeading
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.io.IOException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InboxEntry
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.inbox.InboxItem
import persona.core.inbox.*
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class InboxFoldedLoadTest {
    @get:Rule val rule = createComposeRule()

    private class Inbox(initial: List<InboxRecord>, filter: InboxPreferences = InboxPreferences()) : InboxRepository {
        var source = LarkContentSource(ManagerReads("pairing-one"))
        override val snapshot = MutableStateFlow(InboxSnapshot(records = initial, refreshes = 1,
            contentSource = source, folded = InboxFoldedState.Omitted))
        override val entries = MutableStateFlow(emptyList<InboxEntry>())
        override val preferences = MutableStateFlow(filter)
        override val connectionState = flowOf(ConnectionState.Online)
        val reads = mutableListOf<CompletableDeferred<Unit>>()
        val writes = mutableListOf<Pair<Set<InboxDoneTarget>, InboxBulkAction>>()

        override suspend fun refresh() = Unit
        override suspend fun savePreferences(value: InboxPreferences) { preferences.value = value }
        override suspend fun loadFolded() {
            val read = CompletableDeferred<Unit>()
            reads += read
            snapshot.value = snapshot.value.copy(folded = InboxFoldedState.Loading)
            try { read.await() }
            catch (e: IOException) {
                snapshot.value = snapshot.value.copy(folded = InboxFoldedState.Failed)
                throw e
            }
        }

        fun publish(records: List<InboxRecord>) {
            snapshot.value = snapshot.value.copy(records = records, contentSource = source, folded = InboxFoldedState.Loaded)
        }

        override fun conversation(feedId: String, startPosition: Long?) = flowOf(LarkConversation())
        override suspend fun loadOlder(feedId: String) = Unit
        override suspend fun refreshConversation(feedId: String) = Unit
        override suspend fun setDone(itemId: String, done: Boolean) = Unit
        override suspend fun bulk(items: List<InboxDoneTarget>, action: InboxBulkAction): InboxBulkResult {
            writes += items.toSet() to action
            return InboxBulkResult(changed = items.map { it.id })
        }
        override suspend fun readDraft(target: ReplyTarget): ReplyDraft? = null
        override suspend fun saveDraft(target: ReplyTarget, draft: ReplyDraft) = Unit
        override suspend fun reply(target: ReplyTarget, request: ReplyRequest) = Unit
        override suspend fun downloadFile(file: LarkPart.File): String = error("not used")
    }

    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) = Unit
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }
    private var style by mutableStateOf(AppStyle.Glass)
    private var dark by mutableStateOf(false)

    private fun record(id: String, title: String, tier: String = "noise", version: String = "v-$id") = InboxRecord(
        InboxItem(id, title = title, tier = tier, account = "feishu", kind = "dm", version = version,
            sender = "Example Sender", preview = "A short note"),
        source = "lark", sourceLabel = "Lark",
    )
    private val needs = record("primary", "Approve the plan", tier = "action")
    private val folded = record("folded", "Weekly digest").copy(manager = "assistant")

    private fun show(inbox: Inbox) {
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalRippleConfiguration provides null) {
                    Box(Modifier.fillMaxSize().testTag("inbox").background(PersonaTheme.palette.background)) {
                        InboxScreen(inbox, navigator)
                    }
                }
            }
        }
        rule.waitForIdle()
    }

    private fun choice(label: String) = rule.onNode(hasText(label) and SemanticsMatcher.keyIsDefined(SemanticsProperties.Selected))
    private fun pick(label: String) { choice(label).performScrollTo().performClick(); rule.waitForIdle() }

    private fun shots(state: String) {
        val output = File("build/reports/tests/inbox-folded-shots").also { if (!it.exists()) check(it.mkdirs()) }
        for (appearance in AppStyle.entries) for (night in listOf(false, true)) {
            rule.runOnIdle { style = appearance; dark = night }
            rule.waitForIdle()
            val frame = rule.onNodeWithTag("inbox").captureToImage().asAndroidBitmap()
            val theme = if (night) "dark" else "light"
            File(output, "$state-${appearance.name.lowercase()}-$theme.png").outputStream().use {
                assertTrue(frame.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
        rule.runOnIdle { style = AppStyle.Glass; dark = false }
    }

    @Test fun defaultStaysLightAndOpeningCollapsedLoadsAndRetriesInPlace() {
        val inbox = Inbox(listOf(needs))
        show(inbox)
        rule.onNodeWithText("Approve the plan").assertIsDisplayed()
        choice("Collapsed").assertExists()
        rule.onNodeWithContentDescription("Collapsed, 0").assertDoesNotExist()
        rule.runOnIdle { assertEquals(0, inbox.reads.size) }

        pick("All")
        rule.runOnIdle { assertEquals(0, inbox.reads.size) }
        rule.onNode(hasText("Collapsed") and isHeading()).performScrollTo().performClick()
        rule.onNodeWithText("Loading collapsed items").assertIsDisplayed()
        rule.runOnIdle { assertEquals(1, inbox.reads.size); check(inbox.reads.single().completeExceptionally(IOException())) }
        rule.onNodeWithText("Couldn't load collapsed items.").assertIsDisplayed()
        rule.onNodeWithText("Approve the plan").assertIsDisplayed()
        shots("retry")
        rule.runOnIdle { assertEquals(1, inbox.reads.size) }

        rule.onNodeWithText("Retry").performClick()
        rule.onNodeWithText("Loading collapsed items").assertIsDisplayed()
        rule.runOnIdle {
            assertEquals(2, inbox.reads.size)
            check(inbox.reads.last().complete(Unit))
            inbox.publish(listOf(needs, folded))
        }
        rule.onNodeWithText("Weekly digest").assertIsDisplayed()
        rule.onNodeWithContentDescription("Collapsed, 1").assertExists()
        shots("expanded")
    }

    @Test fun choosingCollapsedOpensItOnDemand() {
        val inbox = Inbox(emptyList())
        show(inbox)
        rule.onNodeWithText("Nothing needs you").assertIsDisplayed()
        rule.onNodeWithText("Your inbox is empty").assertDoesNotExist()
        pick("Collapsed")
        choice("Collapsed").assertIsSelected()
        rule.onNodeWithText("Loading collapsed items").assertIsDisplayed()
        rule.onNodeWithText("Nothing collapsed").assertDoesNotExist()
        rule.runOnIdle { assertEquals(1, inbox.reads.size); check(inbox.reads.single().complete(Unit)); inbox.publish(listOf(needs)) }
        rule.onNodeWithText("Nothing collapsed").assertIsDisplayed()
    }

    @Test fun clearCollapsedWaitsForThePublishedRowsAndUsesTheirVersions() {
        val retained = record("retained", "Retained update", version = "v-old")
        val fresh = retained.copy(item = retained.item.copy(version = "v-new"))
        val inbox = Inbox(listOf(needs, retained))
        show(inbox)
        pick("All")
        rule.onNodeWithText("Clear all").performClick()
        rule.onNodeWithText("Loading collapsed items").assertIsDisplayed()
        rule.runOnIdle { assertEquals(1, inbox.reads.size); check(inbox.reads.single().complete(Unit)) }
        rule.runOnIdle { assertTrue(inbox.writes.isEmpty()); inbox.publish(listOf(needs, fresh, folded)) }
        rule.waitUntil(timeoutMillis = 5_000) { inbox.writes.size == 1 }
        assertEquals(setOf(InboxDoneTarget("retained", "v-new"), InboxDoneTarget("folded", "v-folded", "assistant")) to InboxBulkAction.Done,
            inbox.writes.single())
    }

    @Test fun cleanUpFilteredUsesTheCompleteMatchingCountBeforeConfirming() {
        val noise = (1..10).map { record("note-$it", "Plan update $it") }
        val inbox = Inbox(listOf(needs), InboxPreferences(query = "plan"))
        show(inbox)
        rule.onNodeWithContentDescription("More").performClick()
        rule.onNodeWithText("Clean up filtered").performClick()
        rule.onNodeWithText("Loading collapsed items").assertIsDisplayed()
        rule.runOnIdle {
            assertEquals(1, inbox.reads.size)
            check(inbox.reads.single().complete(Unit))
            inbox.publish(listOf(needs, folded) + noise)
        }
        rule.onNodeWithText("Clean up all?").assertIsDisplayed()
        rule.runOnIdle { assertTrue(inbox.writes.isEmpty()) }
        rule.onNodeWithText("Clean up 11").performClick()
        rule.waitUntil(timeoutMillis = 5_000) { inbox.writes.size == 1 }
        assertEquals((listOf(needs) + noise).map { InboxDoneTarget(it.item.id, it.item.version) }.toSet() to InboxBulkAction.Dismiss,
            inbox.writes.single())
    }

    @Test fun aDifferentPairingCannotCompleteAnEarlierCleanup() {
        val inbox = Inbox(listOf(needs))
        show(inbox)
        rule.onNodeWithContentDescription("More").performClick()
        rule.onNodeWithText("Clean up all").performClick()
        rule.onNodeWithText("Loading collapsed items").assertIsDisplayed()
        rule.runOnIdle {
            assertEquals(1, inbox.reads.size)
            check(inbox.reads.single().complete(Unit))
            inbox.source = LarkContentSource(ManagerReads("pairing-two"))
            inbox.publish(listOf(needs, folded))
        }
        rule.runOnIdle { assertTrue(inbox.writes.isEmpty()) }
        rule.onNodeWithText("Clean up all?").assertDoesNotExist()
    }
}
