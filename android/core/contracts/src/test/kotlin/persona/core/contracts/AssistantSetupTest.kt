package persona.core.contracts

import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import kotlinx.serialization.json.int
import persona.core.contracts.api.ASSISTANT_CONFIGURATION_CONFLICT_CODE
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.isAssistantConfigurationConflict
import persona.core.contracts.api.AutoSupervisionMode
import persona.core.contracts.api.ModelLedBundleApplyRequest
import persona.core.contracts.api.ModelLedBundlePreview
import persona.core.contracts.api.ModelLedBundleSettingKey
import persona.core.contracts.api.OrchestrationPolicy
import persona.core.contracts.api.ConversationTagFilters
import persona.core.contracts.api.StandingMemoryBytes

class AssistantSetupTest {
    @Test fun recentTaskChatsIsOptionalAndWritesOnlyItself() {
        assertNull(JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { }).recentTaskChats)
        val read = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { put("recent_task_chats", true) })
        assertEquals(true, read.recentTaskChats)
        val written = JsonCodec.encodeToJsonElement(AssistantConfigUpdate(recentTaskChats = true)).jsonObject
        assertEquals(setOf("recent_task_chats"), written.keys)
        assertEquals(true, written.getValue("recent_task_chats").jsonPrimitive.boolean)
    }

    @Test fun interjectBackgroundIsOptionalAndWritesOnlyItself() {
        assertNull(JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { }).interjectBackground)
        val queued = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { put("interject_background", false) })
        assertEquals(false, queued.interjectBackground)
        val immediate = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { put("interject_background", true) })
        assertEquals(true, immediate.interjectBackground)
        val written = JsonCodec.encodeToJsonElement(AssistantConfigUpdate(interjectBackground = true)).jsonObject
        assertEquals(setOf("interject_background"), written.keys)
        assertEquals(true, written.getValue("interject_background").jsonPrimitive.boolean)
    }

    @Test fun conversationOrderDistinguishesUnchangedResetAndSavedIds() {
        assertNull(JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { }).conversationOrder)
        val read = JsonCodec.decodeFromJsonElement<AssistantConfig>(
            JsonCodec.parseToJsonElement("""{"conversation_order":["b","unknown","a"]}"""),
        )
        assertEquals(listOf("b", "unknown", "a"), read.conversationOrder)
        assertTrue("null is omitted and leaves the setting unchanged",
            "conversation_order" !in JsonCodec.encodeToJsonElement(AssistantConfigUpdate()).jsonObject)
        val reset = JsonCodec.encodeToJsonElement(AssistantConfigUpdate(conversationOrder = emptyList())).jsonObject
        assertEquals(setOf("conversation_order"), reset.keys)
        assertEquals(emptyList<Nothing>(), reset.getValue("conversation_order").jsonArray)
        val written = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(conversationOrder = listOf("b", "unknown", "a")),
        ).jsonObject.getValue("conversation_order").jsonArray
        assertEquals(listOf("b", "unknown", "a"), written.map { it.jsonPrimitive.content })
    }

    @Test fun conversationTagFiltersDistinguishAbsentNullEmptyAndOrderedArrays() {
        val absent = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { }).conversationTagFilters
        assertFalse(absent.supported)
        assertNull(absent.entries)

        val automatic = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("conversation_tag_filters", JsonNull)
        }).conversationTagFilters
        assertTrue(automatic.supported)
        assertNull(automatic.entries)

        val empty = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("conversation_tag_filters", buildJsonArray { })
        }).conversationTagFilters
        assertEquals(ConversationTagFilters(emptyList()), empty)
        assertTrue(empty.customized)

        val ordered = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("conversation_tag_filters", buildJsonArray {
                add(kotlinx.serialization.json.JsonPrimitive("second"))
                add(kotlinx.serialization.json.JsonPrimitive("first"))
            })
        }).conversationTagFilters
        assertEquals(listOf("second", "first"), ordered.entries)
    }

    @Test fun conversationTagFilterUpdatesWriteExactNullEmptyAndOrderedBodies() {
        assertFalse(JsonCodec.encodeToJsonElement(AssistantConfigUpdate()).jsonObject
            .containsKey("conversation_tag_filters"))
        assertEquals(JsonNull, JsonCodec.encodeToJsonElement(AssistantConfigUpdate(
            conversationTagFilters = ConversationTagFilters(null),
        )).jsonObject.getValue("conversation_tag_filters"))
        assertEquals("""{"conversation_tag_filters":[]}""", JsonCodec.encodeToString(
            AssistantConfigUpdate(conversationTagFilters = ConversationTagFilters(emptyList())),
        ))
        assertEquals("""{"conversation_tag_filters":["second","first"]}""", JsonCodec.encodeToString(
            AssistantConfigUpdate(conversationTagFilters = ConversationTagFilters(listOf("second", "first"))),
        ))
    }

    @Test fun autoSupervisionModeDecodesAllOutcomesOffUnknownLegacyAndAbsent() {
        val older = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { })
        assertNull(older.autoSupervisionMode)
        assertNull(older.autoSupervisionMessages)
        assertNull(older.effectiveSupervisionMode)
        assertFalse(older.supportsSupervisionOutcomes)

        val legacyOn = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("auto_supervision_messages", true)
        })
        assertNull(legacyOn.autoSupervisionMode)
        assertEquals(true, legacyOn.autoSupervisionMessages)
        assertEquals(AutoSupervisionMode.All, legacyOn.effectiveSupervisionMode)
        assertFalse(legacyOn.supportsSupervisionOutcomes)
        assertEquals(AutoSupervisionMode.LEGACY_MODES, legacyOn.supervisionModeChoices)

        val legacyOff = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("auto_supervision_messages", false)
        })
        assertEquals(AutoSupervisionMode.Off, legacyOff.effectiveSupervisionMode)

        for ((wire, expected) in listOf(
            "all" to AutoSupervisionMode.All,
            "outcomes" to AutoSupervisionMode.Outcomes,
            "off" to AutoSupervisionMode.Off,
            "digest_only" to AutoSupervisionMode.Unknown("digest_only"),
        )) {
            val read = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
                put("auto_supervision_mode", wire)
                put("auto_supervision_messages", wire != "off")
            })
            assertEquals(expected, read.autoSupervisionMode)
            assertEquals(expected, read.effectiveSupervisionMode)
            assertTrue(read.supportsSupervisionOutcomes)
            assertEquals(AutoSupervisionMode.ALL_MODES, read.supervisionModeChoices)
        }

        val blankFallsBack = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("auto_supervision_mode", "")
            put("auto_supervision_messages", false)
        })
        assertEquals(AutoSupervisionMode.Off, blankFallsBack.effectiveSupervisionMode)
        assertFalse(blankFallsBack.supportsSupervisionOutcomes)

        val modeUpdate = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(autoSupervisionMode = AutoSupervisionMode.Outcomes),
        ).jsonObject
        assertEquals(setOf("auto_supervision_mode"), modeUpdate.keys)
        assertEquals("outcomes", modeUpdate.getValue("auto_supervision_mode").jsonPrimitive.content)

        val legacyUpdate = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(autoSupervisionMessages = false),
        ).jsonObject
        assertEquals(setOf("auto_supervision_messages"), legacyUpdate.keys)
        assertEquals(false, legacyUpdate.getValue("auto_supervision_messages").jsonPrimitive.boolean)

        val emptyUpdate = JsonCodec.encodeToJsonElement(AssistantConfigUpdate()).jsonObject
        assertFalse("auto_supervision_mode" in emptyUpdate)
        assertFalse("auto_supervision_messages" in emptyUpdate)
    }

    @Test fun supervisionDigestFieldsDecodeOnlyWhenPresentAndWriteSparseUpdates() {
        val older = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { })
        assertNull(older.supervisionDigestEnabled)
        assertNull(older.supervisionBatchMinutes)
        assertNull(older.supervisionTodoIntervalMinutes)
        assertNull(older.supervisionDedupWindowMinutes)

        val read = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("supervision_digest_enabled", true)
            put("supervision_batch_minutes", 15)
            put("supervision_todo_interval_minutes", 7)
            put("supervision_dedup_window_minutes", 9)
        })
        assertEquals(true, read.supervisionDigestEnabled)
        assertEquals(15, read.supervisionBatchMinutes)
        assertEquals(7, read.supervisionTodoIntervalMinutes)
        assertEquals(9, read.supervisionDedupWindowMinutes)

        val update = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(supervisionDigestEnabled = true, supervisionBatchMinutes = 15),
        ).jsonObject
        assertEquals(setOf("supervision_digest_enabled", "supervision_batch_minutes"), update.keys)
        assertEquals(true, update.getValue("supervision_digest_enabled").jsonPrimitive.boolean)
        assertEquals(15, update.getValue("supervision_batch_minutes").jsonPrimitive.int)
        assertFalse("supervision_todo_interval_minutes" in update)
    }

    @Test fun standingMemoryBytesDecodesKnownUnknownAbsentAndWritesExactBytes() {
        val older = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { })
        assertNull(older.memoryExtensionStandingBytes)

        for ((wire, expected) in listOf(
            4096 to StandingMemoryBytes.Kb4,
            8192 to StandingMemoryBytes.Kb8,
            16384 to StandingMemoryBytes.Kb16,
            32768 to StandingMemoryBytes.Unknown(32768),
        )) {
            val read = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
                put("memory_extension_standing_bytes", wire)
            })
            assertEquals(expected, read.memoryExtensionStandingBytes)
            assertEquals(wire, read.memoryExtensionStandingBytes?.bytes)
        }

        val update = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(memoryExtensionStandingBytes = StandingMemoryBytes.Kb8),
        ).jsonObject
        assertEquals(setOf("memory_extension_standing_bytes"), update.keys)
        assertEquals(8192, update.getValue("memory_extension_standing_bytes").jsonPrimitive.int)

        val emptyUpdate = JsonCodec.encodeToJsonElement(AssistantConfigUpdate()).jsonObject
        assertFalse("memory_extension_standing_bytes" in emptyUpdate)
    }

    @Test fun memoryDreamingDecodesBooleanOrAbsentAndWritesSparseUpdate() {
        val older = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { })
        assertNull(older.memoryDreaming)
        val explicitNull = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("memory_dreaming", kotlinx.serialization.json.JsonNull)
        })
        assertNull(explicitNull.memoryDreaming)

        for (value in listOf(false, true)) {
            val read = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
                put("memory_dreaming", value)
            })
            assertEquals(value, read.memoryDreaming)

            val update = JsonCodec.encodeToJsonElement(AssistantConfigUpdate(memoryDreaming = value)).jsonObject
            assertEquals(setOf("memory_dreaming"), update.keys)
            assertEquals(value, update.getValue("memory_dreaming").jsonPrimitive.boolean)
        }

        val emptyUpdate = JsonCodec.encodeToJsonElement(AssistantConfigUpdate()).jsonObject
        assertFalse("memory_dreaming" in emptyUpdate)
    }

    @Test fun orchestrationPolicyDecodesKnownUnknownAbsentAndWritesSparseUpdate() {
        val older = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { })
        assertNull(older.orchestrationPolicy)
        assertNull(older.effectiveOrchestrationPolicy)

        val blank = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("orchestration_policy", "")
        })
        assertEquals(OrchestrationPolicy.Unknown(""), blank.orchestrationPolicy)
        assertNull(blank.effectiveOrchestrationPolicy)

        val guided = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("orchestration_policy", "guided")
        })
        assertEquals(OrchestrationPolicy.Guided, guided.orchestrationPolicy)
        assertEquals(OrchestrationPolicy.Guided, guided.effectiveOrchestrationPolicy)

        val modelLed = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("orchestration_policy", "model_led")
        })
        assertEquals(OrchestrationPolicy.ModelLed, modelLed.orchestrationPolicy)
        assertEquals(OrchestrationPolicy.ModelLed, modelLed.effectiveOrchestrationPolicy)

        val future = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("orchestration_policy", "custom_future")
        })
        assertEquals(OrchestrationPolicy.Unknown("custom_future"), future.orchestrationPolicy)
        assertEquals(OrchestrationPolicy.Unknown("custom_future"), future.effectiveOrchestrationPolicy)

        for (policy in OrchestrationPolicy.OPTIONS) {
            val update = JsonCodec.encodeToJsonElement(AssistantConfigUpdate(orchestrationPolicy = policy)).jsonObject
            assertEquals(setOf("orchestration_policy"), update.keys)
            assertEquals(policy.wire, update.getValue("orchestration_policy").jsonPrimitive.content)
        }

        val emptyUpdate = JsonCodec.encodeToJsonElement(AssistantConfigUpdate()).jsonObject
        assertFalse("orchestration_policy" in emptyUpdate)
    }

    @Test fun modelLedBundleContractsRoundTripAndUnmetCounter() {
        val cfg = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("orchestration_policy", "model_led")
            put("agent_card_supervision", "main_only")
            put("task_lessons", false)
            put("auto_supervision_mode", "all")
            put("autopull_idle_directions", false)
            put("supervision_batch_minutes", 0)
        })
        assertEquals(4, cfg.unmetModelLedCompanionCount)

        val allMet = cfg.copy(
            agentCardSupervision = "supervised",
            taskLessons = true,
            autopullIdleDirections = true,
            supervisionBatchMinutes = 15,
        )
        assertEquals(0, allMet.unmetModelLedCompanionCount)

        val preview = JsonCodec.decodeFromJsonElement<ModelLedBundlePreview>(
            JsonCodec.parseToJsonElement(
                """{
                  "manager":"assistant",
                  "current_policy":"guided",
                  "target_policy":"model_led",
                  "policy_already_met":false,
                  "settings":[
                    {"key":"agent_card_supervision","tool_key":"assistant.agent_card_supervision","current":"main_only","recommended":"supervised","value_kind":"enum","already_met":false,"default_checked":true},
                    {"key":"auto_supervision_mode","tool_key":"assistant.auto_supervision_mode","current":"all","recommended":"all","value_kind":"enum","already_met":true,"default_checked":false},
                    {"key":"future_key","tool_key":"assistant.future_key","current":"a","recommended":"b","value_kind":"enum","already_met":false,"default_checked":false}
                  ],
                  "directories":[
                    {"key":"m1|/srv/app|edit","machine":"m1","machine_name":"Box","directory":"/srv/app","project":"App","online":true,"default_checked":true}
                  ],
                  "already_trusted_count":2,
                  "skipped_offline_count":1
                }""",
            ),
        )
        assertEquals(2, preview.pendingSettings.size)
        assertEquals(1, preview.alreadyMetSettingsCount)
        assertEquals(ModelLedBundleSettingKey.Unknown("future_key"), preview.settings[2].key)
        assertEquals(2, preview.alreadyTrustedCount)
        assertEquals(1, preview.skippedOfflineCount)

        val req = JsonCodec.encodeToJsonElement(
            ModelLedBundleApplyRequest(
                settingKeys = listOf(ModelLedBundleSettingKey.AgentCardSupervision, ModelLedBundleSettingKey.SupervisionBatchMinutes),
                directoryKeys = listOf("m1|/srv/app|edit"),
            ),
        ).jsonObject
        assertEquals(listOf("agent_card_supervision", "supervision_batch_minutes"), req.getValue("setting_keys").jsonArray.map { it.jsonPrimitive.content })
        assertEquals(listOf("m1|/srv/app|edit"), req.getValue("directory_keys").jsonArray.map { it.jsonPrimitive.content })
    }

    @Test fun integrationsV2DistinguishesTrueFalseAndMissingOlderHub() {
        val olderHub = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { })
        assertNull(olderHub.integrationsV2)
        assertFalse(olderHub.unifiedIntegrationsEnabled)

        val explicitNull = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { put("integrations_v2", JsonNull) })
        assertNull(explicitNull.integrationsV2)
        assertFalse(explicitNull.unifiedIntegrationsEnabled)

        val enabled = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { put("integrations_v2", true) })
        assertEquals(true, enabled.integrationsV2)
        assertTrue(enabled.unifiedIntegrationsEnabled)

        val optedOut = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { put("integrations_v2", false) })
        assertEquals(false, optedOut.integrationsV2)
        assertFalse(optedOut.unifiedIntegrationsEnabled)

        assertFalse("sparse update omits integrations_v2",
            "integrations_v2" in JsonCodec.encodeToJsonElement(AssistantConfigUpdate(timezone = "UTC")).jsonObject)
        val writeOff = JsonCodec.encodeToJsonElement(AssistantConfigUpdate(integrationsV2 = false)).jsonObject
        assertEquals(setOf("integrations_v2"), writeOff.keys)
        assertEquals(false, writeOff.getValue("integrations_v2").jsonPrimitive.boolean)

        assertFalse(AssistantSnapshot(integrationsV2 = null).unifiedIntegrationsEnabled)
        assertFalse(AssistantSnapshot(integrationsV2 = false).unifiedIntegrationsEnabled)
        assertTrue(AssistantSnapshot(integrationsV2 = true).unifiedIntegrationsEnabled)
    }

    @Test fun allFourLabsFlagsAndExpectedCasFieldsDecodeStrictlyAndSerializeSparsely() {
        val olderHub = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { })
        assertNull(olderHub.integrationsV2)
        assertNull(olderHub.todosV2)
        assertNull(olderHub.timelineHighlights)
        assertNull(olderHub.agentsHighlights)
        assertFalse(olderHub.unifiedIntegrationsEnabled)
        assertFalse(olderHub.todosV2Enabled)
        assertFalse(olderHub.timelineHighlightsEnabled)
        assertFalse(olderHub.agentsHighlightsEnabled)

        // Malformed non-boolean values degrade safely to null rather than crashing config reads.
        val malformed = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("integrations_v2", "true")
            put("todos_v2", 1)
            put("timeline_highlights", buildJsonObject { })
            put("agents_highlights", JsonNull)
        })
        assertNull(malformed.integrationsV2)
        assertNull(malformed.todosV2)
        assertNull(malformed.timelineHighlights)
        assertNull(malformed.agentsHighlights)

        val modern = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("integrations_v2", true)
            put("todos_v2", false)
            put("timeline_highlights", true)
            put("agents_highlights", false)
        })
        assertEquals(true, modern.integrationsV2)
        assertEquals(false, modern.todosV2)
        assertEquals(true, modern.timelineHighlights)
        assertEquals(false, modern.agentsHighlights)
        assertTrue(modern.unifiedIntegrationsEnabled)
        assertFalse(modern.todosV2Enabled)
        assertTrue(modern.timelineHighlightsEnabled)
        assertFalse(modern.agentsHighlightsEnabled)

        val integrationsCas = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(integrationsV2 = false, expectedIntegrationsV2 = true),
        ).jsonObject
        assertEquals(setOf("integrations_v2", "expected_integrations_v2"), integrationsCas.keys)
        assertEquals(false, integrationsCas.getValue("integrations_v2").jsonPrimitive.boolean)
        assertEquals(true, integrationsCas.getValue("expected_integrations_v2").jsonPrimitive.boolean)

        val todosCas = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(todosV2 = false, expectedTodosV2 = true),
        ).jsonObject
        assertEquals(setOf("todos_v2", "expected_todos_v2"), todosCas.keys)
        assertEquals(false, todosCas.getValue("todos_v2").jsonPrimitive.boolean)
        assertEquals(true, todosCas.getValue("expected_todos_v2").jsonPrimitive.boolean)

        val timelineCas = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(timelineHighlights = true, expectedTimelineHighlights = false),
        ).jsonObject
        assertEquals(setOf("timeline_highlights", "expected_timeline_highlights"), timelineCas.keys)
        assertEquals(true, timelineCas.getValue("timeline_highlights").jsonPrimitive.boolean)
        assertEquals(false, timelineCas.getValue("expected_timeline_highlights").jsonPrimitive.boolean)

        val agentsCas = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(agentsHighlights = true, expectedAgentsHighlights = false),
        ).jsonObject
        assertEquals(setOf("agents_highlights", "expected_agents_highlights"), agentsCas.keys)
        assertEquals(true, agentsCas.getValue("agents_highlights").jsonPrimitive.boolean)
        assertEquals(false, agentsCas.getValue("expected_agents_highlights").jsonPrimitive.boolean)

        val empty = JsonCodec.encodeToJsonElement(AssistantConfigUpdate()).jsonObject
        assertTrue(empty.isEmpty())

        val snapshot = AssistantSnapshot(
            integrationsV2 = true,
            todosV2 = true,
            timelineHighlights = false,
            agentsHighlights = true,
        )
        assertTrue(snapshot.unifiedIntegrationsEnabled)
        assertTrue(snapshot.todosV2Enabled)
        assertFalse(snapshot.timelineHighlightsEnabled)
        assertTrue(snapshot.agentsHighlightsEnabled)

        val codedConflict = object : Exception("changed"), HubCodedFailure {
            override val status: Int = 409
            override val code: String = ASSISTANT_CONFIGURATION_CONFLICT_CODE
        }
        val other409 = object : Exception("busy"), HubCodedFailure {
            override val status: Int = 409
            override val code: String = "busy"
        }
        assertTrue(isAssistantConfigurationConflict(codedConflict))
        assertTrue(isAssistantConfigurationConflict(AssistantRefused(ASSISTANT_CONFIGURATION_CONFLICT_CODE, "changed")))
        assertFalse(isAssistantConfigurationConflict(other409))
        assertFalse(isAssistantConfigurationConflict(IllegalStateException("network")))
    }
}
