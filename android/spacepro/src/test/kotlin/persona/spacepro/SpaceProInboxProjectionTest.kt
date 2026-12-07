package persona.spacepro

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.SpatialAppController
import persona.spacepro.ui.coreOrHubErrorRes

class SpaceProInboxProjectionTest {
    @Test fun parseInboxItemsProjectsPrimaryConfirmedTaskProgressThreadStateAndTerminalDoneKeys() {
        val payload = Json.parseToJsonElement(
            """{
                "items": [
                    {
                        "id": "open-1",
                        "title": "PR #42",
                        "preview": "Needs review",
                        "source": "github",
                        "now": "needs_you",
                        "connector": { "thread": "org/repo#42", "thread_state": "merged" },
                        "linked_tasks": [
                            {
                                "id": "t-suggested",
                                "title": "Suggested",
                                "phase": "active",
                                "via": "link",
                                "link_state": "suggested",
                                "progress_state": "waiting_on_you",
                                "leader_name": "Suggested Lead",
                                "status_line": "Should be ignored"
                            },
                            {
                                "id": "t-working",
                                "title": "Working task",
                                "phase": "active",
                                "via": "link",
                                "link_state": "confirmed",
                                "progress_state": "working",
                                "leader_name": "Worker Lead",
                                "status_line": "Working on tests"
                            },
                            {
                                "id": "t-urgent",
                                "title": "Urgent task",
                                "phase": "active",
                                "via": "entity",
                                "binding_id": "b-1",
                                "following": true,
                                "link_state": "confirmed",
                                "progress_state": "waiting_on_you",
                                "leader_name": "Release Lead",
                                "status_line": "Waiting on you · Approve deploy"
                            }
                        ]
                    },
                    {
                        "id": "done-sup",
                        "title": "Old thread",
                        "preview": "Superseded",
                        "source": "lark",
                        "now": "done_superseded",
                        "done_by": "superseded"
                    },
                    {
                        "id": "done-aged",
                        "title": "Folded noise",
                        "preview": "Inactive",
                        "source": "mail",
                        "now": "done_aged_out",
                        "done_by": "aged_out",
                        "connector": { "thread": "m#1", "thread_state": "closed" }
                    },
                    {
                        "id": "legacy-open",
                        "title": "Legacy item",
                        "preview": "Old hub payload",
                        "source": "mail"
                    }
                ]
            }""",
        ).jsonObject

        val items = SpatialAppController.parseInboxItems(payload)
        assertEquals(4, items.size)

        val open = items[0]
        assertFalse(open.done)
        assertEquals("merged", open.threadState)
        assertEquals("Waiting on you · Approve deploy", open.linkedStatusLine)
        assertEquals("Release Lead", open.linkedLeaderName)
        assertEquals("waiting_on_you", open.linkedProgressState)

        val superseded = items[1]
        assertTrue(superseded.done)
        assertEquals("done_superseded", superseded.now)
        assertEquals("superseded", superseded.doneBy)

        val aged = items[2]
        assertTrue(aged.done)
        assertEquals("done_aged_out", aged.now)
        assertEquals("aged_out", aged.doneBy)
        assertEquals("closed", aged.threadState)

        val legacy = items[3]
        assertFalse(legacy.done)
        assertNull(legacy.linkedStatusLine)
        assertNull(legacy.linkedLeaderName)
        assertNull(legacy.threadState)

        // Only open-1 and legacy-open count as open.
        assertEquals(2, HubParitySnapshot(inboxItems = items).openInboxCount)
    }

    @Test fun allEmittedHubErrorCodesResolveToLocalizedResources() {
        val expectedCodes = listOf(
            "hub_err_connection_refused",
            "hub_err_address_not_found",
            "hub_err_unreachable",
            "hub_err_timeout",
            "hub_err_certificate_mismatch",
            "hub_err_pairing_expired",
            "hub_err_hub_mismatch",
            "hub_err_tls_required",
            "hub_err_incompatible",
            "hub_err_local_network_permission",
            "hub_err_no_network",
            "hub_err_rate_limited",
            "hub_err_access_rejected",
            "hub_err_server",
            "hub_err_protocol",
            "hub_err_transport",
            "hub_err_sender_invalid",
            "hub_err_edited_text_invalid",
            "hub_err_unknown",
            "hub_err_computer_offline",
            "hub_err_computer_reconnecting",
        )
        for (code in expectedCodes) {
            assertNotNull("Expected resource mapping for $code", coreOrHubErrorRes(code))
        }
    }
}
