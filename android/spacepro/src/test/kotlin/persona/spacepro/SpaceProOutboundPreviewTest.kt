package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Column
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.contracts.MessagePreviewReply
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.outboundPreviewSummary
import persona.spacepro.state.SpatialAppearance
import persona.spacepro.ui.SpatialPermissionControls
import persona.spacepro.ui.SpatialWindowTheme
import persona.spacepro.ui.spatialOutboundAllowGate

/** P0-02/P0-04 SpacePro outward preview: canonical preview rendering, read-only editable body and full-preview Allow gate. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w420dp-h700dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProOutboundPreviewTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    private val longBody = (1..8).joinToString("\n") { "Spatial message line $it" }
    private val singleParagraphBody = (1..80).joinToString(" ") { "Spatialwrap$it" }
    private val outwardCard = Interaction(
        id = "spatial-outward",
        machineId = "hub",
        sessionId = "session",
        kind = "permission",
        toolName = "lark_send",
        outwardWrite = true,
        messagePreview = MessagePreview(
            targetName = "Team room",
            body = longBody,
            truncated = true,
            truncationReason = "preview_cap",
            originalRunes = 900,
        ),
    )

    @Test
    fun outwardGateRequiresCanonicalBodyAndExplicitExpand() {
        assertFalse(spatialOutboundAllowGate(outwardCard, previewExpanded = false))
        assertTrue(spatialOutboundAllowGate(outwardCard, previewExpanded = true))
        // Missing preview without editable text fails closed.
        val missing = outwardCard.copy(messagePreview = null)
        assertFalse(spatialOutboundAllowGate(missing, previewExpanded = true))
        // Editable text alone is a canonical readable body (shown read-only by default).
        val editable = outwardCard.copy(messagePreview = null, editableText = "Draft body")
        assertTrue(spatialOutboundAllowGate(editable, previewExpanded = false))
    }

    @Test
    fun collapsedOutwardPreviewDisablesAllowUntilExpanded() {
        val resolved = mutableListOf<AnswerAction>()
        val state = persona.spacepro.state.SpatialUiState(pendingInteractions = listOf(outwardCard))
        rule.setContent {
            val drafts = persona.spacepro.ui.rememberSpatialAnswerDrafts(state)
            persona.spacepro.ui.PendingApprovalList(
                state = state,
                drafts = drafts,
                interactions = listOf(outwardCard),
                focusedOccurrence = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(outwardCard),
                onMarkPlanRead = {},
                onResolve = { _, action, _ -> resolved += action },
            )
        }
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-preview").assertExists()
        rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertExists()
        // M9: the outward full-preview gate keeps Allow disabled while the body is folded.
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        assertTrue(resolved.isEmpty())
    }

    @Test
    fun editableBodyIsReadableBeforeTappingEdit() {
        val editable = outwardCard.copy(messagePreview = null, editableText = "Draft body shown read-only")
        rule.setContent {
            Column {
                SpatialPermissionControls(
                    interaction = editable,
                    isPrimaryCard = true,
                    onResolve = { _, _ -> },
                )
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-editable-body").assertExists()
        rule.onNodeWithTag("spacepro-permission-edit-toggle").assertExists()
    }

    private fun setApproval(
        interaction: Interaction,
        resolved: MutableList<AnswerAction> = mutableListOf(),
    ) {
        val state = persona.spacepro.state.SpatialUiState(pendingInteractions = listOf(interaction))
        rule.setContent {
            val drafts = persona.spacepro.ui.rememberSpatialAnswerDrafts(state)
            persona.spacepro.ui.PendingApprovalList(
                state = state,
                drafts = drafts,
                interactions = listOf(interaction),
                focusedOccurrence = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(interaction),
                onMarkPlanRead = {},
                onResolve = { _, action, _ -> resolved += action },
            )
        }
    }

    @Test
    fun singleParagraphOverflowGateBlocksAllowUntilExpanded() {
        val single = outwardCard.copy(
            messagePreview = MessagePreview(targetName = "Team room", body = singleParagraphBody),
        )
        assertEquals(1, single.outboundPreviewSummary().bodyLines)
        assertFalse(spatialOutboundAllowGate(single, previewExpanded = false, previewOverflows = true))
        assertTrue(spatialOutboundAllowGate(single, previewExpanded = true, previewOverflows = true))
        assertTrue(spatialOutboundAllowGate(single, previewExpanded = false, previewOverflows = false))
        assertFalse(spatialOutboundAllowGate(outwardCard, previewExpanded = false, previewOverflows = false))
    }

    @Test
    fun singleParagraphVisualOverflowShowsExpandAndBlocksAllowUntilExpanded() {
        val single = outwardCard.copy(
            messagePreview = MessagePreview(targetName = "Team room", body = singleParagraphBody),
        )
        assertEquals("single paragraph has one explicit line", 1, single.outboundPreviewSummary().bodyLines)
        val resolved = mutableListOf<AnswerAction>()
        setApproval(single, resolved)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-body").assertExists()
        // bodyLines == 1 is not folded by line count; the visual overflow keeps Allow disabled until expand.
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists()
        assertTrue(resolved.isEmpty())
    }

    @Test
    fun foldedPreviewBlocksAllowAndAlwaysUntilExpanded() {
        val card = outwardCard.copy(alwaysHonored = true)
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsEnabled()
    }

    @Test
    fun collapseAfterExpandRelocksAllowAndAlways() {
        val card = outwardCard.copy(alwaysHonored = true)
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsNotEnabled()
    }

    @Test
    fun singleParagraphOverflowBlocksAllowAndAlwaysUntilExpanded() {
        val card = outwardCard.copy(
            alwaysHonored = true,
            messagePreview = MessagePreview(targetName = "Team room", body = singleParagraphBody),
        )
        assertEquals(1, card.outboundPreviewSummary().bodyLines)
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsEnabled()
    }

    @Test
    fun subjectIsShownWhenPresent() {
        val card = outwardCard.copy(
            messagePreview = outwardCard.messagePreview!!.copy(subject = "Release plan"),
        )
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-subject").assertExists()
            .assertTextContains("Release plan", substring = true)
    }

    @Test
    fun subjectIsOmittedWhenBlank() {
        val card = outwardCard.copy(
            messagePreview = outwardCard.messagePreview!!.copy(subject = "   "),
        )
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-subject").assertDoesNotExist()
    }

    @Test
    fun previewAndEditableTextRenderTheFullBodyOnceKeepingMetadataEditorAndAllowGate() {
        val editable = (1..8).joinToString("\n") { "Spatial editable line $it" }
        val card = outwardCard.copy(
            editableText = editable,
            messagePreview = MessagePreview(
                targetName = "Team room",
                subject = "Release plan",
                mentions = listOf("Alice"),
                senderLabel = "Persona Bot",
                attachments = listOf("report.pdf"),
                replyPreview = MessagePreviewReply(sender = "Ops", text = "Quoted original"),
                body = "Spatial preview body",
                truncated = true,
                truncationReason = "preview_cap",
                originalRunes = 900,
            ),
        )
        setApproval(card)
        rule.waitForIdle()
        // Metadata stays visible.
        rule.onNodeWithTag("spacepro-outbound-target").assertExists()
        rule.onNodeWithTag("spacepro-outbound-subject").assertExists()
            .assertTextContains("Release plan", substring = true)
        rule.onNodeWithTag("spacepro-outbound-mentions").assertExists()
        rule.onNodeWithTag("spacepro-outbound-sender").assertExists()
        rule.onNodeWithTag("spacepro-outbound-attachments").assertExists()
        rule.onNodeWithTag("spacepro-outbound-reply").assertExists()
        rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertExists()
        // The body renders once, in SpatialOutboundPreview; the editable section keeps only its Edit text control.
        rule.onAllNodesWithTag("spacepro-outbound-body").assertCountEquals(1)
        rule.onNodeWithTag("spacepro-outbound-body").assertTextContains(editable, substring = true)
        rule.onAllNodesWithTag("spacepro-permission-editable-body").assertCountEquals(0)
        rule.onAllNodesWithText(editable, useUnmergedTree = true).assertCountEquals(1)
        // Expand gate still blocks Allow until the full editable body is shown.
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        // Editing still opens the full editable text input.
        rule.onNodeWithTag("spacepro-permission-edit-toggle").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-edit-input").assertExists()
    }
}
