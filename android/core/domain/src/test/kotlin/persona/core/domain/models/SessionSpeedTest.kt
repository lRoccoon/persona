package persona.core.domain.models

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ServiceTier
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities

class SessionSpeedTest {
    private val codexTiers = listOf(
        ServiceTier("ultrafast", "Ultrafast"),
        ServiceTier("priority", "Fast", "Faster inference"),
        ServiceTier("default", "Standard"),
    )

    private fun codex(
        tier: String? = null,
        tiers: List<ServiceTier> = codexTiers,
        status: String = "idle",
        caps: SessionCapabilities? = SessionCapabilities(read = true, send = true),
    ) = Session(
        machineId = "box",
        sessionId = "s-cx",
        agent = "codex",
        sourceKind = "codex_app_server",
        status = status,
        state = status,
        capabilities = caps,
        serviceTier = tier,
        serviceTiers = tiers,
    )

    @Test fun normalizesAliasesAndOrdersOptionsStandardFastUltrafast() {
        assertEquals("standard", SessionSpeed.speedId("default"))
        assertEquals("fast", SessionSpeed.speedId("priority"))
        assertEquals("ultrafast", SessionSpeed.speedId("ultrafast"))
        assertEquals("", SessionSpeed.speedId(null))

        val ordered = SessionSpeed.options(codex())
        assertEquals(listOf("standard", "fast", "ultrafast"), ordered.map { it.id })
        assertEquals("Faster inference", ordered[1].description)
    }

    @Test fun olderHubWithEmptyTiersHidesSpeedAndOmitsRequests() {
        val oldHub = codex(tiers = emptyList())
        assertTrue(SessionSpeed.options(oldHub).isEmpty())
        assertFalse(SessionSpeed.canSwitch(oldHub))
        assertNull(SessionSpeed.nativeTier(oldHub, "fast"))
        assertNull(SessionSpeed.step(oldHub, "fast", always = true))
        assertNull(SessionSpeed.step(oldHub, "standard", always = true))
    }

    @Test fun olderHubAdvertisingFastAloneKeepsStandardImplicit() {
        val legacyFastOnly = codex(tiers = listOf(ServiceTier("priority", "Fast")))
        assertEquals(listOf("standard", "fast"), SessionSpeed.options(legacyFastOnly).map { it.id })
        assertTrue(SessionSpeed.canSwitch(legacyFastOnly))
        assertEquals("priority", SessionSpeed.nativeTier(legacyFastOnly, "fast"))
        assertEquals("default", SessionSpeed.nativeTier(legacyFastOnly, "standard"))
        assertNull(SessionSpeed.nativeTier(legacyFastOnly, "ultrafast"))
    }

    @Test fun omitsDefaultStandardWhenUnchangedAndPreservesNativeWireIds() {
        val atDefault = codex(tier = null)
        assertNull(SessionSpeed.badge(atDefault))
        assertNull("picking implicit standard sends nothing", SessionSpeed.step(atDefault, "standard"))
        assertEquals(ModeStep.Speed("priority"), SessionSpeed.step(atDefault, "fast"))
        assertEquals(ModeStep.Speed("ultrafast"), SessionSpeed.step(atDefault, "ultrafast"))

        val atFast = codex(tier = "priority")
        assertEquals("fast", SessionSpeed.badge(atFast))
        assertNull("already at fast", SessionSpeed.step(atFast, "fast"))
        assertEquals(ModeStep.Speed("default"), SessionSpeed.step(atFast, "standard"))
        assertEquals(ModeStep.Speed("ultrafast"), SessionSpeed.step(atFast, "ultrafast"))
        assertNull("unsupported tier never sends another tier", SessionSpeed.step(atFast, "turbo", always = true))
    }

    @Test fun gatesOnLiveOnlineSendableNonAssistant() {
        assertTrue(SessionSpeed.canSwitch(codex()))
        assertFalse(SessionSpeed.canSwitch(codex(status = "offline")))
        assertFalse(SessionSpeed.canSwitch(codex(caps = SessionCapabilities(read = true, send = false))))
        assertFalse(SessionSpeed.canSwitch(codex().copy(assistant = true)))
        assertFalse(SessionSpeed.canSwitch(codex(tiers = listOf(ServiceTier("default", "Standard")))))
    }

    @Test fun assistantLiveSpeedAndStartSpeedHelpersAlignWithWireContract() {
        val assistant = codex().copy(assistant = true)
        assertTrue(SessionSpeed.canSwitchAssistant(assistant))
        assertFalse(SessionSpeed.canSwitchAssistant(codex()))
        assertFalse(SessionSpeed.canSwitchAssistant(assistant.copy(status = "offline")))
        assertFalse(SessionSpeed.canSwitchAssistant(assistant.copy(serviceTiers = emptyList())))
        assertEquals(ModeStep.Speed("priority"), SessionSpeed.assistantStep(assistant, "fast"))
        assertEquals(ModeStep.Speed("ultrafast"), SessionSpeed.assistantStep(assistant, "ultrafast"))
        assertNull(SessionSpeed.assistantStep(assistant, "standard"))
        assertEquals(ModeStep.Speed("default"), SessionSpeed.assistantStep(assistant.copy(serviceTier = "priority"), "standard"))

        assertEquals(listOf("standard", "fast", "ultrafast"), SessionSpeed.startOptions(codexTiers).map { it.id })
        assertTrue(SessionSpeed.startOptions(listOf(ServiceTier("default", "Standard"))).isEmpty())
        assertEquals("priority", SessionSpeed.startTier(codexTiers, "fast"))
        assertEquals("priority", SessionSpeed.startTier(codexTiers, "priority"))
        assertEquals("ultrafast", SessionSpeed.startTier(codexTiers, "ultrafast"))
        assertNull(SessionSpeed.startTier(codexTiers, "standard"))
        assertNull(SessionSpeed.startTier(emptyList(), "fast"))
    }
}
