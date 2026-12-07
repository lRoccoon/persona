package persona.core.contracts

import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.HubManager

class InboxLinkedTaskWireTest {
    @Test fun decodesAll18LinkedTaskFieldsAndExtendedFollowAndConnector() {
        val raw = JsonCodec.parseToJsonElement(
            """{
                "id": "github:101",
                "status": "working",
                "now": "waiting",
                "connector": {
                    "thread": "org/repo#101",
                    "label": "PR",
                    "thread_state": "merged",
                    "can_reply": true
                },
                "follow": {
                    "who": "Release Lead",
                    "next": "Verify canary metrics",
                    "check_at": "2026-12-08T09:00:00Z",
                    "target_kind": "task",
                    "task_id": "t-1",
                    "external_ref": "github:org/repo#101"
                },
                "linked_tasks": [
                    {
                        "id": "t-1",
                        "title": "Ship release",
                        "phase": "active",
                        "via": "entity",
                        "binding_id": "bind-1",
                        "following": true,
                        "link_id": "lnk-1",
                        "link_state": "confirmed",
                        "source_kind": "binding",
                        "confidence": "high",
                        "progress_state": "waiting_on_you",
                        "progress_summary": "Needs final sign-off",
                        "progress_on": "Deploy checklist",
                        "progress_at": "2026-12-07T10:30:00Z",
                        "leader_name": "Release Lead",
                        "leader_machine_id": "mac-1",
                        "leader_session_id": "sess-1",
                        "status_line": "Waiting on you · Needs final sign-off"
                    }
                ]
            }""",
        ).jsonObject

        val fields = inboxEventFields(raw)
        assertEquals("task", fields.follow?.targetKind)
        assertEquals("t-1", fields.follow?.taskId)
        assertEquals("github:org/repo#101", fields.follow?.externalRef)
        assertEquals("2026-12-08T09:00:00Z", fields.follow?.checkAt)

        val task = fields.linkedTasks.single()
        assertEquals("t-1", task.id)
        assertEquals("Ship release", task.title)
        assertEquals("active", task.phase)
        assertEquals("entity", task.via)
        assertEquals("bind-1", task.bindingId)
        assertTrue(task.following)
        assertEquals("lnk-1", task.linkId)
        assertEquals("confirmed", task.linkState)
        assertEquals("binding", task.sourceKind)
        assertEquals("high", task.confidence)
        assertEquals("waiting_on_you", task.progressState)
        assertEquals("Needs final sign-off", task.progressSummary)
        assertEquals("Deploy checklist", task.progressOn)
        assertEquals("2026-12-07T10:30:00Z", task.progressAt)
        assertEquals("Release Lead", task.leaderName)
        assertEquals("mac-1", task.leaderMachineId)
        assertEquals("sess-1", task.leaderSessionId)
        assertEquals("Waiting on you · Needs final sign-off", task.statusLine)

        val wireItem = JsonCodec.decodeFromJsonElement<InboxItem>(raw)
        assertEquals("merged", wireItem.connector?.threadState)
        assertEquals(fields.follow, wireItem.follow)
        assertEquals(fields.linkedTasks, wireItem.linkedTasks)
    }

    @Test fun linkStateDefaultsToConfirmedForNMinus1AndToleratesUnknownEnumsAndMalformedFields() {
        val raw = JsonCodec.parseToJsonElement(
            """{
                "id": "lark:1",
                "linked_tasks": [
                    {"id": "t-n1", "title": "Legacy", "phase": "future_phase", "via": "link"},
                    {"id": "t-blank", "title": "BlankState", "link_state": "", "progress_state": "future_progress", "progress_at": "bad-ts", "following": "yes", "extra_field": 123},
                    {"id": "t-unknown", "title": "FutureState", "link_state": "pending_future"},
                    {"id": "", "title": "DropBlankId"},
                    42
                ]
            }""",
        ).jsonObject

        val fields = inboxEventFields(raw)
        assertFalse("linked_tasks alone must not flip phase-1 present", fields.present)
        assertEquals(3, fields.linkedTasks.size)

        assertEquals("confirmed", fields.linkedTasks[0].linkState)
        assertEquals("future_phase", fields.linkedTasks[0].phase)

        assertEquals("confirmed", fields.linkedTasks[1].linkState)
        assertEquals("future_progress", fields.linkedTasks[1].progressState)
        assertNull(fields.linkedTasks[1].progressAt)
        assertFalse(fields.linkedTasks[1].following)

        assertEquals("pending_future", fields.linkedTasks[2].linkState)
    }

    @Test fun decodesHelloReadOnlyAndManagerTasksCapabilities() {
        val hello = ServerEvent.decode("""{"type":"hello","hub_id":"h1","read_only":true,"features":["tasks_inbox_v1"]}""") as Hello
        assertTrue(hello.readOnly)
        val olderHello = ServerEvent.decode("""{"type":"hello","hub_id":"h1"}""") as Hello
        assertFalse(olderHello.readOnly)

        val manager = JsonCodec.decodeFromString(
            HubManager.serializer(),
            """{"id":"m1","online":true,"tasks_contracts_v1":true,"tasks_write_routes_v1":true,"tasks_inbox_v1":true}""",
        )
        assertEquals(true, manager.tasksContractsV1)
        assertEquals(true, manager.tasksWriteRoutesV1)
        assertEquals(true, manager.tasksInboxV1)
    }
}
