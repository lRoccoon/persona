package persona.feature.chat

import android.content.ClipboardManager
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.api.*
import persona.core.contracts.generated.*
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.moduleapi.LocalUIPlacementState

/** 360dp Robolectric UI tests for Issue #26554 / DESIGN_SYSTEM.md §4.9 unified Share sheet and menus. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class AgentShareDefaultHubUiTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    @Test fun defaultHubWithNoActiveLinksOpensStraightToShortCreateFormWithLosslessMarkdown() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "https://persona.example.com"
            publicOriginForCreate = "https://persona.example.com"
            siteResponse = SharingSite(
                origin = "https://persona.example.com",
                defaultOrigin = "https://persona.example.com",
                source = SharingSite.SOURCE_DEFAULT,
                ready = true,
                http = false,
                privateNetwork = false,
                canEdit = true,
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(
                        SessionKey("synthetic-machine", "synthetic-session"),
                        remember { api },
                        onDismiss = {},
                        title = "Release notes review",
                    )
                }
            }
        }
        rule.onNodeWithTag("agent-share-form").assertExists()
        rule.onNodeWithTag("agent-share-prerequisites").assertDoesNotExist()
        rule.onNodeWithTag("agent-share-summary-title").assertTextEquals("Release notes review")
        rule.onNodeWithText("Updated render_markdown in ~/dir.", substring = true).assertExists()
        rule.onNodeWithTag("agent-share-tools-switch").assertExists()
        rule.onNodeWithTag("agent-share-future-switch").assertExists()
        rule.onNodeWithTag("agent-share-link-settings").assertExists()
        rule.onNodeWithTag("agent-share-link-settings-body").assertDoesNotExist()
        // Creating a link auto-copies the new URL to clipboard and shows the created-and-copied banner.
        rule.onNodeWithTag("agent-share-submit").performClick()
        rule.waitForIdle()
        assertEquals(1, api.createCount)
        assertEquals("Release notes review", api.createRequest?.title)
        assertNull(api.createRequest?.acknowledgement)
        rule.onNodeWithTag("agent-share-created-banner").assertExists()
        val clipboard = rule.activity.getSystemService(ClipboardManager::class.java)
        val copied = clipboard.primaryClip?.getItemAt(0)?.text?.toString().orEmpty()
        assertTrue("Expected auto-copied URL, got $copied", copied.startsWith("https://persona.example.com/share/"))
    }

    @Test fun shareSheetOmitsTitleWhenPlaceholderAndKeepsOwnerWordsVerbatimAlongsideTableReply() {
        val typed = "Run each verbatim:\n1) find ~/project -not -path '*/.*' | sort\n2) du -sh ~/project/*\nThen summarize **briefly**."
        val reply = "Here is a summary.\n\n| Item | Notes |\n| --- | --- |\n| Calendar | Meetings and reminders |"
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            siteResponse = SharingSite(origin = "https://persona.example.com", source = SharingSite.SOURCE_DEFAULT, ready = true)
            catalogResponse = ShareCatalog(
                canShare = true,
                canIncludeFuture = true,
                snapshotId = "synthetic-snapshot",
                snapshotVersion = "v1",
                expiresAt = "2099-01-01T00:00:00Z",
                complete = true,
                totalMessages = 2,
                firstMessageAt = "2026-12-10T09:00:00Z",
                lastMessageAt = "2026-12-10T09:05:00Z",
                recentMessages = listOf(
                    ShareMessage("m1", "user", typed),
                    ShareMessage("m2", "assistant", reply),
                ),
                messages = listOf(
                    ShareCatalogMessage("m1", "user", typed, true),
                    ShareCatalogMessage("m2", "assistant", reply, true),
                ),
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(
                        SessionKey("synthetic-machine", "synthetic-session"),
                        remember { api },
                        onDismiss = {},
                        title = "",
                    )
                }
            }
        }
        rule.onNodeWithTag("agent-share-summary").assertExists()
        rule.onNodeWithTag("agent-share-summary-title").assertDoesNotExist()
        rule.onNodeWithTag("agent-share-snippet-plain").assertTextEquals(typed)
        rule.onNodeWithTag("agent-share-snippet-markdown").assertTextContains("Calendar · Meetings and reminders", substring = true)
        rule.onAllNodesWithText("| --- |", substring = true).assertCountEquals(0)
        rule.onNodeWithTag("agent-share-submit").performClick()
        rule.waitForIdle()
        assertEquals(1, api.createCount)
        assertNull("Untitled share must omit title", api.createRequest?.title)
    }

    @Test fun privateNetworkWithPublicProxyShowsOneClickAndManualDisabledReasonLight() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "https://proxy.example.com"
            siteResponse = SharingSite(
                origin = "",
                defaultOrigin = "",
                source = "",
                ready = false,
                http = false,
                privateNetwork = true,
                canEdit = true,
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
                }
            }
        }
        rule.onNodeWithTag("agent-share-prerequisites").assertExists()
        rule.onNodeWithText("Sharing needs an internet address").assertExists()
        rule.onNodeWithText("https://proxy.example.com").assertExists()
        rule.onNodeWithText("Use this address").assertExists().assertIsEnabled()
        rule.onNodeWithText("Use another address").assertExists()
        rule.onNodeWithTag("agent-share-form").assertDoesNotExist()

        // Switching to manual entry shows disabled Save with clear missing-input reason, then maps site_private_address.
        rule.onNodeWithTag("agent-share-site-use-other").performScrollTo().performClick()
        rule.onNodeWithTag("agent-share-site-save").assertIsNotEnabled()
        rule.onNodeWithText("Enter an internet address to save.").assertExists()
        val lanHost = listOf(192, 168, 1, 5).joinToString(".")
        api.setSiteError = AgentShareFailure("site_private_address", 400)
        rule.onNode(hasSetTextAction()).performTextInput("http://$lanHost")
        rule.onNodeWithTag("agent-share-site-save").assertIsEnabled().performClick()
        rule.onNodeWithText("Private or local network addresses", substring = true).assertExists()

        // Returning to current address and tapping "Use this address" unlocks the create form immediately.
        api.setSiteError = null
        rule.onNodeWithTag("agent-share-site-back-current").performScrollTo().performClick()
        rule.onNodeWithTag("agent-share-site-use-current").performScrollTo().performClick()
        assertEquals("https://proxy.example.com", api.savedOrigins.last())
        rule.onNodeWithTag("agent-share-form").assertExists()
    }

    @Test fun multiPersonHubListsDeviceAndSitePrerequisitesTogetherWithoutInternalJargon() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            listError = AgentShareFailure("owner_enrollment_required", 403)
            catalogError = AgentShareFailure("owner_enrollment_required", 403)
            siteResponse = SharingSite(origin = "", ready = false, privateNetwork = true, canEdit = false, reason = "needs_admin")
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
                }
            }
        }
        rule.onNodeWithText("Before you can share, finish these steps").assertExists()
        rule.onNodeWithTag("agent-share-need-device").assertExists()
        rule.onNodeWithTag("agent-share-need-site").assertExists()
        rule.onNodeWithText("Allow this device to share").assertExists()
        rule.onNodeWithText("Sharing needs an internet address").assertExists()
        rule.onNodeWithTag("agent-share-form").assertDoesNotExist()
        // Verify none of the internal words appear anywhere on screen.
        for (forbidden in listOf("enrolled", "verified owner", "primary hub", "trusted administrator")) {
            rule.onAllNodesWithText(forbidden, substring = true, ignoreCase = true).assertCountEquals(0)
        }
    }

    @Test fun activeLinkRowSupportsStopSharingConfirmationAndFoldsPastLinks() {
        val active = syntheticShare()
        val expired = syntheticShare(status = "expired", publicUrl = null).copy(shareId = "old-1")
        val api = ShareModelApi().apply {
            share = active
            liveShares = listOf(active, expired)
            siteResponse = SharingSite(origin = "https://share.example.test", ready = true)
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
                }
            }
        }
        rule.onNodeWithTag("agent-share-row-sealed").assertExists()
        rule.onNodeWithTag("agent-share-copy-sealed").assertExists()
        rule.onNodeWithTag("agent-share-stop-sealed").assertExists()
        rule.onNodeWithTag("agent-share-past-toggle").assertExists()
        rule.onNodeWithTag("agent-share-past-list").assertDoesNotExist()

        // Expand past links header.
        rule.onNodeWithTag("agent-share-past-toggle").performScrollTo().performClick()
        rule.onNodeWithTag("agent-share-past-list").assertExists()

        // Stop sharing asks once in a confirmation dialog and revokes immediately.
        rule.onNodeWithTag("agent-share-stop-sealed").performScrollTo().performClick()
        rule.onNodeWithText("Stop sharing this link?").assertExists()
        rule.onAllNodesWithText("Stop sharing").onLast().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("agent-share-row-sealed").assertDoesNotExist()
        rule.onNodeWithText("Stopped and expired links (2)").assertExists()
    }

    @Test fun httpSharingShowsWarningBesideButtonAndSubmitsWithoutCheckbox() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            insecureTransport = true
            siteResponse = SharingSite(origin = "http://share.example.test", ready = true, http = true)
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
            }
        }
        rule.onNodeWithTag("agent-share-http-warning").assertExists()
        rule.onNodeWithTag("agent-share-submit").assertIsEnabled().performClick()
        rule.waitForIdle()
        assertEquals(1, api.createCount)
        assertEquals(ShareAcknowledgement.insecureTransportOnly(), api.createRequest?.acknowledgement)
    }

    @Test fun unreadyViewerWithOriginAndCanEditTrueShowsUnreadyState() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            siteResponse = SharingSite(
                origin = "https://persona.example.com",
                defaultOrigin = "https://persona.example.com",
                source = SharingSite.SOURCE_DEFAULT,
                ready = false,
                http = false,
                privateNetwork = false,
                canEdit = true,
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
            }
        }
        rule.onNodeWithTag("agent-share-site-unready").assertExists()
        rule.onNodeWithText("Sharing pages aren't installed yet").assertExists()
        rule.onNodeWithTag("agent-share-form").assertDoesNotExist()
    }

    @Test fun privateNetworkOnlyModeExplainsSharingIsOff() {
        val lanHost = listOf(10, 0, 0, 5).joinToString(".")
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "http://$lanHost:8080"
            siteResponse = SharingSite(
                origin = "",
                source = "",
                ready = false,
                privateNetwork = true,
                canEdit = false,
                reason = "private_network",
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
            }
        }
        rule.onNodeWithTag("agent-share-site-private-off").assertExists()
        rule.onNodeWithText("Sharing links are off").assertExists()
        rule.onNodeWithText("only works on your private network", substring = true).assertExists()
    }

    @Test fun chatHeaderOverflowPutsShareFirstAndFoldsDeveloperItemsIntoOneSubmenu() {
        val session = Session(
            machineId = "mac",
            sessionId = "sess-42",
            title = "Release work",
            assistant = true,
            cwd = "/workspace/demo",
            paneId = "w1:p1",
            agent = "claude",
        )
        val machine = Machine("mac", name = "MacBook", online = true)
        val menuOpen = mutableStateOf(false)
        val rec = listOf(
            UIPlacementBucket(
                UIPlacementScope("global"),
                UIPlacementRegionID("core/conversation.header"),
                ConversationHeaderAction.entries.map {
                    UIPlacementEntry(
                        it.id,
                        visibility = it.defaultVisibility,
                        binding = UIPlacementBinding(hosts = listOf("android")),
                    )
                },
            ),
        )
        val pinnedLayout = MutableStateFlow(
            UIPlacementEditorState(
                snapshot = UIPlacementSnapshot(
                    layout = UIPlacementLayout(
                        baseline = rec,
                        overrides = listOf(
                            UIPlacementBucket(
                                UIPlacementScope("android:compact"),
                                UIPlacementRegionID("core/conversation.header"),
                                listOf(UIPlacementEntry(ConversationHeaderAction.Share.id, visibility = UIPlacementVisibility.Pinned)),
                            ),
                        ),
                    ),
                    recommendation = UIPlacementRecommendation(baseline = rec),
                ),
                access = UIPlacementAccess.Ready,
            ),
        )
        val usePinned = mutableStateOf(false)
        val unlisted = mutableStateOf(false)
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalUIPlacementState provides if (usePinned.value) pinnedLayout else null,
                ) {
                    val scope = androidx.compose.runtime.rememberCoroutineScope()
                    val chromeState = remember { ChatChromeState(rule.activity.resources, null, scope, {}, {}) }
                    ChatHeader(
                        session = session.copy(unlisted = unlisted.value),
                        machine = machine,
                        sessions = listOfNotNull(session.takeUnless { unlisted.value }),
                        state = chromeState,
                        connection = ConnectionState.Online,
                        readOnly = false,
                        onBack = {},
                        onOpenSession = null,
                        onConnectionDetails = null,
                        onOverlay = {},
                        agentShares = { ShareModelApi().apply { targetKind = ShareTargetKind.Assistant } },
                        menuOpen = menuOpen,
                    )
                }
            }
        }
        // By default Share is in overflow (no standalone header button), and Developer items are folded.
        rule.onNodeWithContentDescription("Share conversation").assertDoesNotExist()
        rule.onNodeWithContentDescription("More actions").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Share conversation").assertExists()
        rule.onNodeWithText("Developer").assertExists()
        rule.onNodeWithText("Copy resume command").assertDoesNotExist()
        rule.onNodeWithText("Copy folder path").assertDoesNotExist()
        rule.onNodeWithText("Copy session ID").assertDoesNotExist()

        // Opening Developer submenu exposes all developer-only items.
        rule.onNodeWithText("Developer").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Session details").assertExists()
        rule.onNodeWithText("Copy folder path").assertExists()
        rule.onNodeWithText("Copy session ID").assertExists()
        rule.onNodeWithText("Copy resume command").assertExists()

        // When pinned via Interface Layout, Share button renders directly in the header for Persona conversations too.
        usePinned.value = true
        rule.waitForIdle()
        rule.onNodeWithContentDescription("Share conversation").assertExists()
        rule.runOnIdle { unlisted.value = true }
        rule.onNodeWithContentDescription("Share conversation").assertDoesNotExist()
        rule.runOnIdle { unlisted.value = false }
        rule.onNodeWithContentDescription("Share conversation").assertExists()
    }

    @Config(qualifiers = "zh-w360dp-h780dp-xhdpi")
    @Test fun localizedChinesePrivateNetworkGuidanceRendersCleanly() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "https://proxy.example.com"
            siteResponse = SharingSite(origin = "", ready = false, privateNetwork = true, canEdit = true)
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
                }
            }
        }
        rule.onNodeWithText("分享需要可从公网访问的地址").assertExists()
        rule.onNodeWithText("使用这个地址").assertExists()
        rule.onNodeWithText("使用其他地址").assertExists()
    }

    @Config(qualifiers = "ja-w360dp-h780dp-xhdpi")
    @Test fun localizedJapanesePrivateNetworkGuidanceRendersCleanly() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "https://proxy.example.com"
            siteResponse = SharingSite(origin = "", ready = false, privateNetwork = true, canEdit = true)
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
                }
            }
        }
        rule.onNodeWithText("共有にはインターネットから開けるアドレスが必要です").assertExists()
        rule.onNodeWithText("このアドレスを使う").assertExists()
        rule.onNodeWithText("別のアドレスを使う").assertExists()
    }

    @Test fun assistantShareUsesFrozenLabelAcrossRecentPickerPreviewAndRenamedEditShare() {
        val saved = syntheticShare().copy(shareId = "saved-nova", revision = 3L, contentVersion = 4L)
        val api = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            share = saved
            liveShares = listOf(saved)
            siteResponse = SharingSite(origin = "https://persona.example.com", source = SharingSite.SOURCE_DEFAULT, ready = true)
            catalogResponse = ShareCatalog(
                canShare = true,
                canIncludeFuture = true,
                snapshotId = "snap-1",
                snapshotVersion = "v1",
                expiresAt = "2099-01-01T00:00:00Z",
                complete = true,
                totalMessages = 2,
                agentLabel = "Atlas",
                recentMessages = listOf(
                    ShareMessage("m1", "user", "Plan a weekend trip"),
                    ShareMessage("m2", "assistant", "Here is a two-day itinerary."),
                ),
                messages = listOf(
                    ShareCatalogMessage("m1", "user", "Plan a weekend trip", true),
                    ShareCatalogMessage("m2", "assistant", "Here is a two-day itinerary.", true),
                ),
            )
            messagesHandler = { _, _ ->
                ShareMessages(
                    revision = 3L,
                    contentVersion = 4L,
                    agentLabel = "Nova",
                    messages = listOf(
                        ShareMessage("s1", "user", "Earlier prompt"),
                        ShareMessage("s2", "assistant", "Frozen historical answer"),
                    ),
                )
            }
            previewHandler = { req ->
                val label = if (req.operation == "update" && req.snapshotId == null) "Nova" else "Atlas"
                SharePreview(
                    previewId = "pv-${previewRequests.size}",
                    expiresAt = "2099-01-01T00:00:00Z",
                    policyVersion = 1,
                    canCreate = true,
                    selectedCount = 2,
                    omittedCount = 0,
                    agentLabel = label,
                    messages = listOf(
                        ShareMessage("p1", "user", "Earlier prompt"),
                        ShareMessage("p2", "assistant", "Preview body"),
                    ),
                )
            }
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(
                        SessionKey("synthetic-machine", "asst-session"),
                        remember { api },
                        onDismiss = {},
                        title = "Weekend trip",
                    )
                }
            }
        }
        // 1. Existing share edit list preserves frozen historical assistant name "Nova" (not current catalog "Atlas").
        rule.onNodeWithTag("agent-share-edit-saved-nova").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("agent-share-edit-panel").assertExists()
        rule.onAllNodesWithText("You").assertCountEquals(1)
        rule.onAllNodesWithText("Nova").assertCountEquals(1)
        rule.onAllNodesWithText("Atlas").assertCountEquals(0)
        rule.onAllNodesWithText("Agent").assertCountEquals(0)

        // 2. Previewing the existing share sends share_id + revision + content_version and renders frozen "Nova".
        rule.onNodeWithTag("agent-share-preview").assertIsEnabled().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("agent-share-full-preview").assertExists()
        rule.onAllNodesWithText("Nova").assertCountEquals(2) // edit panel underneath + full preview
        assertEquals("saved-nova", api.previewRequests.last().shareId)
        assertEquals(3L, api.previewRequests.last().expectedRevision)
        assertEquals(4L, api.previewRequests.last().expectedContentVersion)
        rule.onNodeWithText("Close").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("agent-share-cancel").performClick()
        rule.waitForIdle()

        // 3. New link form: recent messages + Choose picker + create preview all use current catalog's "Atlas".
        rule.onNodeWithTag("agent-share-new-link").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onAllNodesWithText("You").assertCountEquals(1)
        rule.onAllNodesWithText("Atlas").assertCountEquals(1)
        rule.onAllNodesWithText("Agent").assertCountEquals(0)

        rule.onNodeWithText("Choose").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("agent-share-picker").assertExists()
        rule.onAllNodesWithText("You").assertCountEquals(1)
        rule.onAllNodesWithText("Atlas").assertCountEquals(1)
        rule.onAllNodesWithText("Agent").assertCountEquals(0)

        rule.onNodeWithText("All").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("agent-share-preview").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("agent-share-full-preview").assertExists()
        rule.onAllNodesWithText("Atlas").assertCountEquals(2)
    }

    @Test fun unnamedAssistantFallsBackToPersonaWhileAgentSessionKeepsGenericAgent() {
        val assistantApi = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = SharingSite(origin = "https://persona.example.com", ready = true)
            catalogResponse = ShareCatalog(
                canShare = true,
                canIncludeFuture = true,
                snapshotId = "snap-legacy",
                snapshotVersion = "v1",
                expiresAt = "2099-01-01T00:00:00Z",
                complete = true,
                totalMessages = 2,
                agentLabel = null,
                recentMessages = listOf(
                    ShareMessage("u1", "user", "What is your name?"),
                    ShareMessage("a1", "assistant", "I can help with your schedule."),
                ),
                messages = listOf(
                    ShareCatalogMessage("u1", "user", "What is your name?", true),
                    ShareCatalogMessage("a1", "assistant", "I can help with your schedule.", true),
                ),
            )
            previewHandler = {
                SharePreview(
                    previewId = "pv-legacy",
                    expiresAt = "2099-01-01T00:00:00Z",
                    policyVersion = 1,
                    canCreate = true,
                    selectedCount = 2,
                    omittedCount = 0,
                    agentLabel = "   ",
                    messages = listOf(
                        ShareMessage("u1", "user", "What is your name?"),
                        ShareMessage("a1", "assistant", "I can help with your schedule."),
                    ),
                )
            }
        }
        val agentApi = ShareModelApi().apply {
            targetKind = ShareTargetKind.Agent
            liveShares = emptyList()
            siteResponse = SharingSite(origin = "https://persona.example.com", ready = true)
            catalogResponse = ShareCatalog(
                canShare = true,
                canIncludeFuture = true,
                snapshotId = "snap-agent",
                snapshotVersion = "v1",
                expiresAt = "2099-01-01T00:00:00Z",
                complete = true,
                totalMessages = 2,
                agentLabel = "Claude Code",
                recentMessages = listOf(
                    ShareMessage("u1", "user", "Run the test suite"),
                    ShareMessage("a1", "assistant", "All tests passed."),
                ),
                messages = listOf(
                    ShareCatalogMessage("u1", "user", "Run the test suite", true),
                    ShareCatalogMessage("a1", "assistant", "All tests passed.", true),
                ),
            )
        }
        val useAssistant = mutableStateOf(true)
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(
                        SessionKey("synthetic-machine", if (useAssistant.value) "asst" else "agent"),
                        if (useAssistant.value) assistantApi else agentApi,
                        onDismiss = {},
                    )
                }
            }
        }
        // Unnamed assistant falls back to untranslated Persona across recent messages and full preview.
        rule.onAllNodesWithText("You").assertCountEquals(1)
        rule.onAllNodesWithText("Persona").assertCountEquals(1)
        rule.onAllNodesWithText("Agent").assertCountEquals(0)
        rule.onNodeWithTag("agent-share-preview").performClick()
        rule.waitForIdle()
        rule.onAllNodesWithText("Persona").assertCountEquals(2)
        rule.onNodeWithText("Close").performClick()
        rule.waitForIdle()

        // Agent session keeps generic Agent even when agent_label is "Claude Code".
        useAssistant.value = false
        rule.waitForIdle()
        rule.onAllNodesWithText("You").assertCountEquals(1)
        rule.onAllNodesWithText("Agent").assertCountEquals(1)
        rule.onAllNodesWithText("Claude Code").assertCountEquals(0)
        rule.onAllNodesWithText("Persona").assertCountEquals(0)
    }

    @Config(qualifiers = "zh-w360dp-h780dp-xhdpi")
    @Test fun localizedChineseAssistantShareKeepsPersonaUntranslatedAndUserLocalized() {
        val api = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = SharingSite(origin = "https://persona.example.com", ready = true)
            catalogResponse = ShareCatalog(
                canShare = true,
                canIncludeFuture = true,
                snapshotId = "snap-zh",
                snapshotVersion = "v1",
                expiresAt = "2099-01-01T00:00:00Z",
                complete = true,
                totalMessages = 2,
                agentLabel = null,
                recentMessages = listOf(
                    ShareMessage("u1", "user", "帮我整理行程"),
                    ShareMessage("a1", "assistant", "好的，这是行程安排。"),
                ),
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(SessionKey("synthetic-machine", "asst-zh"), remember { api }, {})
                }
            }
        }
        rule.onAllNodesWithText("你").assertCountEquals(1)
        rule.onAllNodesWithText("Persona").assertCountEquals(1)
        rule.onAllNodesWithText("Agent").assertCountEquals(0)
    }

    @Config(qualifiers = "ja-w360dp-h780dp-xhdpi")
    @Test fun localizedJapaneseAssistantKeepsPersonaUntranslatedWhileAgentUsesJapaneseRoleWord() {
        val assistantApi = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = SharingSite(origin = "https://persona.example.com", ready = true)
            catalogResponse = ShareCatalog(
                canShare = true,
                canIncludeFuture = true,
                snapshotId = "snap-ja-asst",
                snapshotVersion = "v1",
                expiresAt = "2099-01-01T00:00:00Z",
                complete = true,
                totalMessages = 2,
                agentLabel = null,
                recentMessages = listOf(
                    ShareMessage("u1", "user", "予定をまとめて"),
                    ShareMessage("a1", "assistant", "予定をまとめました。"),
                ),
            )
        }
        val agentApi = ShareModelApi().apply {
            targetKind = ShareTargetKind.Agent
            liveShares = emptyList()
            siteResponse = SharingSite(origin = "https://persona.example.com", ready = true)
            catalogResponse = ShareCatalog(
                canShare = true,
                canIncludeFuture = true,
                snapshotId = "snap-ja-agent",
                snapshotVersion = "v1",
                expiresAt = "2099-01-01T00:00:00Z",
                complete = true,
                totalMessages = 2,
                agentLabel = "Claude Code",
                recentMessages = listOf(
                    ShareMessage("u1", "user", "テストを実行して"),
                    ShareMessage("a1", "assistant", "すべて成功しました。"),
                ),
            )
        }
        val useAssistant = mutableStateOf(true)
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(
                        SessionKey("synthetic-machine", if (useAssistant.value) "asst-ja" else "agent-ja"),
                        if (useAssistant.value) assistantApi else agentApi,
                        {},
                    )
                }
            }
        }
        rule.onAllNodesWithText("あなた").assertCountEquals(1)
        rule.onAllNodesWithText("Persona").assertCountEquals(1)
        rule.onAllNodesWithText("エージェント").assertCountEquals(0)

        useAssistant.value = false
        rule.waitForIdle()
        rule.onAllNodesWithText("あなた").assertCountEquals(1)
        rule.onAllNodesWithText("エージェント").assertCountEquals(1)
        rule.onAllNodesWithText("Persona").assertCountEquals(0)
    }
}
