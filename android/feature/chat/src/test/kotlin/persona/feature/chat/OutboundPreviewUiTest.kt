package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.contracts.MessagePreviewReply
import persona.core.designsystem.PersonaTheme
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.OutboundDraftHash
import persona.core.domain.answer.outboundPreviewSummary

/** P0-02/P0-04 outbound preview UI: canonical block, full editable body, expandable summary, truncation notice. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp")
class OutboundPreviewUiTest {
    @get:Rule val rule = createComposeRule()

    private fun layoutOf(tag: String): TextLayoutResult {
        val layouts = mutableListOf<TextLayoutResult>()
        val ok = rule.onNodeWithTag(tag, useUnmergedTree = true).fetchSemanticsNode()
            .config[SemanticsActions.GetTextLayoutResult].action!!(layouts)
        assertTrue(ok)
        return layouts.last()
    }

    @Test
    fun outboundPreviewBlockRendersCanonicalMetadataBodyExpandAndTruncationNotice() {
        val body = (1..8).joinToString("\n") { "Message line $it" }
        val card = Interaction(
            id = "ix-preview",
            machineId = "m1",
            sessionId = "s1",
            kind = "permission",
            toolName = "lark_send",
            outwardWrite = true,
            senderOptions = null,
            messagePreview = MessagePreview(
                targetName = "Ops room",
                mentions = listOf("Alice"),
                body = body,
                truncated = true,
                truncationReason = "preview_cap",
                originalRunes = 8001,
                senderLabel = "Persona Bot",
                attachments = listOf("report.pdf"),
                replyPreview = MessagePreviewReply(sender = "Ops", text = "Quoted original"),
            ),
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) {
                    InteractionForm(
                        interaction = card,
                        machine = null,
                        draft = AnswerDraft(),
                        update = {},
                        busy = false,
                        uncertain = false,
                        full = true,
                        onAnswer = { _, _, _ -> },
                        onTerminal = null,
                        onExpand = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        // M7: InteractionPanel's form renders OutboundPreviewBlock.
        rule.onNodeWithTag("outbound-preview").assertExists()
        rule.onNodeWithTag("outbound-preview-target").assertTextContains("Ops room", substring = true)
        rule.onNodeWithTag("outbound-preview-mentions").assertTextContains("@Alice", substring = true)
        rule.onNodeWithTag("outbound-preview-sender").assertTextContains("Persona Bot", substring = true)
        rule.onNodeWithTag("outbound-preview-attachments").assertTextContains("report.pdf", substring = true)
        rule.onNodeWithTag("outbound-preview-reply").assertTextContains("Quoted original", substring = true)
        rule.onNodeWithTag("outbound-preview-truncation-notice").assertIsDisplayed()
            .assertTextContains("8001", substring = true)
        rule.onNodeWithTag("outbound-preview-body").assertTextEquals(body)
        val collapsed = layoutOf("outbound-preview-body")
        assertTrue("long body starts folded", collapsed.hasVisualOverflow)
        assertEquals("folded body lines", 4, collapsed.lineCount)

        rule.onNodeWithTag("outbound-preview-expand").assertIsDisplayed().performClick()
        rule.waitForIdle()
        val expanded = layoutOf("outbound-preview-body")
        assertFalse("expanded body shows full text", expanded.hasVisualOverflow)
        assertEquals("expanded body lines", 8, expanded.lineCount)
    }

    @Test
    fun editableTextSectionShowsFullBodyBeforeTappingEdit() {
        val original = "Original editable body\nSecond line"
        val card = Interaction(
            id = "ix-editable",
            machineId = "m1",
            sessionId = "s1",
            kind = "permission",
            toolName = "lark_send",
            editableText = original,
            senderOptions = null,
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) {
                    InteractionForm(
                        interaction = card,
                        machine = null,
                        draft = AnswerDraft(),
                        update = {},
                        busy = false,
                        uncertain = false,
                        full = true,
                        onAnswer = { _, _, _ -> },
                        onTerminal = null,
                        onExpand = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        // M6: the body is read-only visible by default, not hidden behind the Edit button alone.
        rule.onNodeWithTag("permission-editable-text-body").assertIsDisplayed().assertTextEquals(original)
        rule.onNodeWithTag("permission-edit-text-toggle").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("permission-edit-text-input").assertExists()
    }

    @Test
    fun outboundPreviewSubjectIsShownWhenPresentAndOmittedWhenBlank() {
        val withSubject = Interaction(
            id = "ix-subject", machineId = "m1", sessionId = "s1", kind = "permission", toolName = "mail_send",
            outwardWrite = true, messagePreview = MessagePreview(targetName = "Ops room", subject = "Release plan", body = "Hello"),
        )
        var card by mutableStateOf(withSubject)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) { OutboundPreviewBlock(card) }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("outbound-preview-subject").assertIsDisplayed()
            .assertTextContains("Release plan", substring = true)
        rule.runOnIdle {
            card = withSubject.copy(messagePreview = withSubject.messagePreview!!.copy(subject = "   "))
        }
        rule.waitForIdle()
        rule.onNodeWithTag("outbound-preview-subject").assertDoesNotExist()
    }

    @Test
    fun previewAndEditableTextRenderTheFullBodyOnceKeepingMetadataEditorAndExpandGate() {
        val editable = (1..8).joinToString("\n") { "Editable line $it" }
        val card = Interaction(
            id = "ix-both", machineId = "m1", sessionId = "s1", kind = "permission", toolName = "mail_send",
            outwardWrite = true,
            editableText = editable,
            draftSha256 = OutboundDraftHash.sha256Hex(editable),
            senderOptions = null,
            messagePreview = MessagePreview(
                targetName = "Ops room", subject = "Release plan", mentions = listOf("Alice"),
                senderLabel = "Persona Bot", attachments = listOf("report.pdf"),
                replyPreview = MessagePreviewReply(sender = "Ops", text = "Quoted original"),
                body = "Server preview body", truncated = true, truncationReason = "preview_cap", originalRunes = 800,
            ),
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) {
                    InteractionForm(
                        interaction = card,
                        machine = null,
                        draft = AnswerDraft(),
                        update = {},
                        busy = false,
                        uncertain = false,
                        full = true,
                        onAnswer = { _, _, _ -> },
                        onTerminal = null,
                        onExpand = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        // Metadata stays visible alongside the single editable body.
        rule.onNodeWithTag("outbound-preview-target").assertTextContains("Ops room", substring = true)
        rule.onNodeWithTag("outbound-preview-subject").assertTextContains("Release plan", substring = true)
        rule.onNodeWithTag("outbound-preview-mentions").assertTextContains("@Alice", substring = true)
        rule.onNodeWithTag("outbound-preview-sender").assertTextContains("Persona Bot", substring = true)
        rule.onNodeWithTag("outbound-preview-attachments").assertTextContains("report.pdf", substring = true)
        rule.onNodeWithTag("outbound-preview-reply").assertTextContains("Quoted original", substring = true)
        rule.onNodeWithTag("outbound-preview-truncation-notice").assertIsDisplayed()
            .assertTextContains("800", substring = true)
        // The body appears once, in the preview block; the editor section keeps only its Edit text control.
        rule.onAllNodesWithTag("outbound-preview-body").assertCountEquals(1)
        rule.onNodeWithTag("outbound-preview-body").assertTextEquals(editable)
        rule.onAllNodesWithTag("permission-editable-text-body").assertCountEquals(0)
        rule.onAllNodesWithText(editable, useUnmergedTree = true).assertCountEquals(1)
        // Expand gate still reveals the full editable body.
        val collapsed = layoutOf("outbound-preview-body")
        assertTrue(collapsed.hasVisualOverflow)
        rule.onNodeWithTag("outbound-preview-expand").assertIsDisplayed().performClick()
        rule.waitForIdle()
        val expanded = layoutOf("outbound-preview-body")
        assertFalse(expanded.hasVisualOverflow)
        assertEquals(8, expanded.lineCount)
        // The editor still opens with the full text for editing.
        rule.onNodeWithTag("permission-edit-text-toggle").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("permission-edit-text-input").assertExists()
    }

    @Test
    fun phoneAllowAndAlwaysGatesWaitForFoldedOutboundPreviewExpansion() {
        val body = (1..8).joinToString("\n") { "Phone preview line $it" }
        val card = Interaction(
            id = "ix-phone-gate", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "lark_send", outwardWrite = true, alwaysHonored = true,
            messagePreview = MessagePreview(targetName = "Ops room", body = body),
        )
        val state = OutboundPreviewExpandState()
        assertFalse(phoneOutboundActionAllowed(card, AnswerAction.Allow, state))
        assertFalse(phoneOutboundActionAllowed(card, AnswerAction.Always, state))
        assertTrue(phoneOutboundActionAllowed(card, AnswerAction.Deny, state))
        state.expanded = true
        assertTrue(phoneOutboundActionAllowed(card, AnswerAction.Allow, state))
        assertTrue(phoneOutboundActionAllowed(card, AnswerAction.Always, state))

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) {
                    InteractionForm(
                        interaction = card,
                        machine = null,
                        draft = AnswerDraft(),
                        update = {},
                        busy = false,
                        uncertain = false,
                        full = true,
                        onAnswer = { _, _, _ -> },
                        onTerminal = null,
                        onExpand = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("Allow").assertIsNotEnabled()
        rule.onNodeWithTag("outbound-preview-expand").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Allow").assertIsEnabled()
    }

    @Test
    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    fun phoneSingleParagraphVisualOverflowKeepsAllowDisabledUntilExpanded() {
        val paragraph = (1..60).joinToString(" ") { "Phonewrap$it" }
        val card = Interaction(
            id = "ix-phone-wrap", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "lark_send", outwardWrite = true,
            messagePreview = MessagePreview(targetName = "Ops room", body = paragraph),
        )
        assertEquals(1, card.outboundPreviewSummary().bodyLines)
        val state = OutboundPreviewExpandState()
        state.hasVisualOverflow = true
        assertFalse(phoneOutboundActionAllowed(card, AnswerAction.Allow, state))
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) {
                    InteractionForm(
                        interaction = card,
                        machine = null,
                        draft = AnswerDraft(),
                        update = {},
                        busy = false,
                        uncertain = false,
                        full = true,
                        onAnswer = { _, _, _ -> },
                        onTerminal = null,
                        onExpand = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        val bodyLayout = layoutOf("outbound-preview-body")
        assertTrue(bodyLayout.hasVisualOverflow)
        rule.onNodeWithTag("outbound-preview-expand").assertIsDisplayed()
        rule.onNodeWithText("Allow").assertIsNotEnabled()
        rule.onNodeWithTag("outbound-preview-expand").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Allow").assertIsEnabled()
    }

    @Test
    fun phoneOwnerReplyWaitsForExpandRelocksOnCollapseAndCardSwitch() {
        val body = (1..8).joinToString("\n") { "Owner approval line $it" }
        val ownerCard = Interaction(
            id = "ix-owner-folded", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "lark_send", outwardWrite = true,
            ownerProposal = true, approvalBatchId = "batch-1", ownerApprovalPhrases = listOf("approve"),
            messagePreview = MessagePreview(targetName = "Ops room", body = body),
        )
        val state = OutboundPreviewExpandState()
        assertFalse(phoneOutboundActionAllowed(ownerCard, AnswerAction.OwnerReply, state))
        assertFalse(phoneOutboundActionAllowed(ownerCard, AnswerAction.Allow, state))
        assertFalse(phoneOutboundActionAllowed(ownerCard, AnswerAction.Always, state))
        assertTrue(phoneOutboundActionAllowed(ownerCard, AnswerAction.Deny, state))
        state.expanded = true
        assertTrue(phoneOutboundActionAllowed(ownerCard, AnswerAction.OwnerReply, state))
        assertTrue(phoneOutboundActionAllowed(ownerCard, AnswerAction.Allow, state))
        assertTrue(phoneOutboundActionAllowed(ownerCard, AnswerAction.Always, state))

        val answered = mutableListOf<AnswerAction>()
        var current by mutableStateOf(ownerCard)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) {
                    InteractionForm(
                        interaction = current,
                        machine = null,
                        draft = AnswerDraft(),
                        update = {},
                        busy = false,
                        uncertain = false,
                        full = true,
                        onAnswer = { action, _, _ -> answered += action },
                        onTerminal = null,
                        onExpand = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        val ownerLabel = "Reply \u201Capprove\u201D once"
        rule.onNodeWithText("Allow").assertIsNotEnabled()
        rule.onNodeWithText(ownerLabel).assertIsNotEnabled().performClick()
        rule.waitForIdle()
        assertTrue(answered.isEmpty())

        rule.onNodeWithTag("outbound-preview-expand").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Allow").assertIsEnabled()
        rule.onNodeWithText(ownerLabel).assertIsEnabled().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("permission-confirm-bar").assertExists()
        rule.onNodeWithTag("permission-confirm-submit").assertIsEnabled()

        // Collapsing while the confirmation bar is open locks it again and blocks submission.
        rule.onNodeWithTag("outbound-preview-expand").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("permission-confirm-submit").assertIsNotEnabled().performClick()
        rule.waitForIdle()
        assertTrue(answered.isEmpty())

        rule.onNodeWithTag("outbound-preview-expand").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("permission-confirm-submit").assertIsEnabled().performClick()
        rule.waitForIdle()
        assertEquals(listOf(AnswerAction.OwnerReply), answered)

        // Collapsing after expand locks OwnerReply and Allow again.
        rule.onNodeWithTag("outbound-preview-expand").performClick()
        rule.waitForIdle()
        rule.onNodeWithText(ownerLabel).assertIsNotEnabled()
        rule.onNodeWithText("Allow").assertIsNotEnabled()

        // Switching to another card starts locked even though the previous card was expanded.
        rule.onNodeWithTag("outbound-preview-expand").performClick()
        rule.waitForIdle()
        rule.onNodeWithText(ownerLabel).assertIsEnabled()
        rule.runOnIdle {
            current = ownerCard.copy(id = "ix-owner-other", createdAt = "2026-12-29T04:00:00Z")
        }
        rule.waitForIdle()
        rule.onNodeWithText(ownerLabel).assertIsNotEnabled()
        rule.onNodeWithText("Allow").assertIsNotEnabled()
    }

    @Test
    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    fun phoneOwnerReplySingleParagraphOverflowWaitsForExpand() {
        val paragraph = (1..40).joinToString(" ") { "Ownerwrap$it" }
        val ownerCard = Interaction(
            id = "ix-owner-wrap", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "lark_send", outwardWrite = true,
            ownerProposal = true, approvalBatchId = "batch-2", ownerApprovalPhrases = listOf("approve"),
            messagePreview = MessagePreview(targetName = "Ops room", body = paragraph),
        )
        assertEquals(1, ownerCard.outboundPreviewSummary().bodyLines)
        val state = OutboundPreviewExpandState()
        state.hasVisualOverflow = true
        assertFalse(phoneOutboundActionAllowed(ownerCard, AnswerAction.OwnerReply, state))
        state.expanded = true
        assertTrue(phoneOutboundActionAllowed(ownerCard, AnswerAction.OwnerReply, state))

        val answered = mutableListOf<AnswerAction>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) {
                    InteractionForm(
                        interaction = ownerCard,
                        machine = null,
                        draft = AnswerDraft(),
                        update = {},
                        busy = false,
                        uncertain = false,
                        full = true,
                        onAnswer = { action, _, _ -> answered += action },
                        onTerminal = null,
                        onExpand = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        assertTrue(layoutOf("outbound-preview-body").hasVisualOverflow)
        val ownerLabel = "Reply \u201Capprove\u201D once"
        rule.onNodeWithText("Allow").assertIsNotEnabled()
        rule.onNodeWithText(ownerLabel).assertIsNotEnabled().performClick()
        rule.waitForIdle()
        assertTrue(answered.isEmpty())

        rule.onNodeWithTag("outbound-preview-expand").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Allow").assertIsEnabled()
        rule.onNodeWithText(ownerLabel).assertIsEnabled()

        rule.onNodeWithTag("outbound-preview-expand").performClick()
        rule.waitForIdle()
        rule.onNodeWithText(ownerLabel).assertIsNotEnabled()
        rule.onNodeWithText("Allow").assertIsNotEnabled()
    }

    @Test
    fun permissionSummaryExpandsBeyondTwoLines() {
        val command = (1..6).joinToString("\n") { "echo line-$it" }
        val card = Interaction(
            id = "ix-bash",
            machineId = "m1",
            sessionId = "s1",
            kind = "permission",
            toolName = "Bash",
            toolInput = JsonObject(mapOf("command" to JsonPrimitive(command))),
            summary = null,
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) { PermissionRequestSummary(card) }
            }
        }
        rule.waitForIdle()
        val collapsed = layoutOf("permission-request-summary")
        assertEquals("summary starts at two lines", 2, collapsed.lineCount)
        assertTrue(collapsed.hasVisualOverflow)
        rule.onNodeWithTag("permission-summary-expand").assertIsDisplayed().performClick()
        rule.waitForIdle()
        val expanded = layoutOf("permission-request-summary")
        assertEquals("expanded summary shows all lines", 6, expanded.lineCount)
        assertFalse(expanded.hasVisualOverflow)
    }
}
