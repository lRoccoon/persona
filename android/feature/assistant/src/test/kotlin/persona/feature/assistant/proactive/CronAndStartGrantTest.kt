package persona.feature.assistant.proactive

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasScrollAction
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onFirst
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.test.performTextReplacement
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import java.time.ZoneId
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowLooper
import persona.core.contracts.Machine
import persona.core.contracts.SessionKey
import persona.core.contracts.api.CronPreview
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.api.StartGrant
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHubFeatures
import persona.core.designsystem.PersonaTheme
import persona.core.hub.HubError
import persona.core.hub.HubFailure

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp")
class CronAndStartGrantTest {
    @get:Rule val rule = createComposeRule()

    private class FakeCronGrantApi(
        initial: List<ScheduledTask>,
        var timezone: String? = "Asia/Shanghai",
        var previewHandler: (String) -> CronPreview = { expr ->
            if (expr.startsWith("99")) {
                throw HubFailure(HubError.Server, "minute out of range (0-59)", status = 400)
            }
            CronPreview(
                cron = expr,
                text = "Runs on $expr",
                timezone = timezone ?: "UTC",
                nextRuns = listOf("2026-11-02T01:00:00Z", "2026-11-03T01:00:00Z"),
            )
        },
    ) : ProactiveApi {
        var table = initial
        val previews = mutableListOf<String>()
        val revoked = mutableListOf<Pair<String, String?>>()

        override suspend fun tasks(): List<ScheduledTask> = table
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
        override suspend fun deleteTask(id: String) {}
        override suspend fun runTask(id: String) = SessionKey("mac-1", "run-1")
        override suspend fun freshTask(id: String) = table.first { it.id == id }
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun assistantMachine(): String = "mac-1"
        override suspend fun assistantTimezone(): String? = timezone
        override suspend fun previewCron(expression: String): CronPreview {
            previews += expression
            return previewHandler(expression)
        }
        override suspend fun revokeTaskStartGrant(id: String, kind: String?): ScheduledTask {
            revoked += id to kind
            val current = table.first { it.id == id }
            val remaining = if (kind.isNullOrBlank()) emptyList()
            else current.startGrant?.kinds.orEmpty().filterNot { it == kind }
            val updated = current.copy(startGrant = remaining.takeIf { it.isNotEmpty() }?.let { StartGrant(kinds = it) })
            table = table.map { if (it.id == id) updated else it }
            return updated
        }
    }

    @Test fun liveHubCronPreviewShowsNextRunsBlocksOn400AndDegradesOn404() {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        try {
            val api = FakeCronGrantApi(emptyList())
            val say = ProactiveText(ApplicationProvider.getApplicationContext())
            val store = ProactiveStore(api, scope, say)
            runBlocking { store.refresh() }

            val now = Instant.parse("2026-11-02T02:00:00Z")
            val zone = ZoneId.of("Asia/Shanghai")

            rule.setContent {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    val state by store.state.collectAsState()
                    CompositionLocalProvider(LocalHubFeatures provides setOf(ScheduledTask.CRON_FEATURE)) {
                        TaskEditorPage(
                            id = null,
                            template = TaskDraft(title = "Build patrol", prompt = "Check build"),
                            state = state,
                            store = store,
                            now = now,
                            zone = zone,
                            onClose = {},
                            onOpenConversation = {},
                            onAllRuns = {},
                            onRunNow = {},
                        )
                    }
                }
            }

            fun awaitTag(expectedExpr: String, expectedTag: String) {
                rule.mainClock.advanceTimeBy(400)
                ShadowLooper.idleMainLooper(400, TimeUnit.MILLISECONDS)
                rule.waitUntil(3_000) {
                    ShadowLooper.idleMainLooper()
                    api.previews.lastOrNull() == expectedExpr &&
                        rule.onAllNodesWithTag(expectedTag).fetchSemanticsNodes().isNotEmpty()
                }
                rule.waitForIdle()
            }

            rule.onNodeWithText("Cron").performClick()
            rule.waitForIdle()
            // Switch to Custom mode and verify debounced hub preview + next runs + hub 400 validation error.
            rule.onNodeWithText("Custom").performClick()
            awaitTag("0 9 * * 1-5", "cron-preview-text")
            rule.onNodeWithTag("cron-preview-text").assertTextContains("Runs on 0 9 * * 1-5")
            rule.onNodeWithTag("cron-preview-next-runs").assertIsDisplayed()
            rule.onNodeWithText("Add").assertIsEnabled()

            // A 5-field expression that passes local check but fails hub range check blocks Save.
            rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("cron-expression-field")))
                .performTextReplacement("99 9 * * *")
            awaitTag("99 9 * * *", "cron-preview-error")
            rule.onNodeWithTag("cron-preview-error").assertTextContains("minute out of range", substring = true)
            rule.onNodeWithText("Add").assertIsNotEnabled()

            // Older hub 404 gracefully falls back to local validation without blocking Save.
            api.previewHandler = { throw HubFailure(HubError.Server, "Not found", status = 404) }
            rule.onNodeWithTag("cron-example-0 10 1 * *").performClick()
            rule.mainClock.advanceTimeBy(400)
            ShadowLooper.idleMainLooper(400, TimeUnit.MILLISECONDS)
            rule.waitUntil(3_000) {
                ShadowLooper.idleMainLooper()
                api.previews.lastOrNull() == "0 10 1 * *"
            }
            rule.waitForIdle()
            assertTrue(rule.onAllNodesWithTag("cron-preview-error").fetchSemanticsNodes().isEmpty())
            rule.onNodeWithText("Add").assertIsEnabled()
        } finally {
            scope.cancel()
        }
    }

    @Test fun startGrantShowsResolvedMachineAndRevokePreservesUnsavedDraftAcrossStyles() {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        try {
            val task = ScheduledTask(
                id = "routine-1",
                title = "Nightly check",
                prompt = "Check repo health",
                repeats = ScheduledTask.DAILY,
                time = "09:00",
                enabled = true,
                startGrant = StartGrant(
                    kinds = listOf(
                        "mac-1|/work/persona|readonly",
                        "mac-1|/work/persona|edit",
                    ),
                    grantedAt = "2026-11-01T00:00:00Z",
                ),
            )
            val api = FakeCronGrantApi(listOf(task))
            val say = ProactiveText(ApplicationProvider.getApplicationContext())
            val store = ProactiveStore(api, scope, say)
            runBlocking { store.refresh() }

            val machines = listOf(Machine(id = "mac-1~grp1", name = "Studio Mac"))
            var style by mutableStateOf(AppStyle.Glass)
            val now = Instant.parse("2026-11-02T02:00:00Z")
            val zone = ZoneId.of("Asia/Shanghai")

            rule.setContent {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = style) {
                    val state by store.state.collectAsState()
                    TaskEditorPage(
                        id = "routine-1",
                        template = null,
                        state = state,
                        store = store,
                        now = now,
                        zone = zone,
                        onClose = {},
                        onOpenConversation = {},
                        onAllRuns = {},
                        onRunNow = {},
                        machines = machines,
                    )
                }
            }

            // Edit the title (unsaved draft) before revoking a grant.
            rule.onNode(hasSetTextAction() and hasText("Nightly check")).performTextReplacement("Nightly edited")
            rule.waitForIdle()

            for (nextStyle in AppStyle.entries) {
                rule.runOnIdle { style = nextStyle }
                rule.onAllNodes(hasScrollAction()).onFirst().performScrollToNode(hasTestTag("start-grant-revoke-0"))
                rule.onNodeWithText("Starts without asking").assertIsDisplayed()
                rule.onNodeWithText("Read-only").assertIsDisplayed()
                rule.onNodeWithText("Can edit files").assertIsDisplayed()
            }

            // Revoke the first grant kind; verify exact raw kind sent & unsaved title preserved.
            rule.onNodeWithTag("start-grant-revoke-0").performClick()
            rule.waitForIdle()
            assertEquals(listOf("routine-1" to "mac-1|/work/persona|readonly"), api.revoked)
            assertTrue(rule.onAllNodes(hasText("Read-only")).fetchSemanticsNodes().isEmpty())
            rule.onNodeWithText("Can edit files").assertIsDisplayed()
            rule.onAllNodes(hasScrollAction()).onFirst().performScrollToNode(hasText("Nightly edited"))
            rule.onNodeWithText("Nightly edited").assertIsDisplayed()
        } finally {
            scope.cancel()
        }
    }
}
