package persona.core.domain.models

import persona.core.contracts.AgentState
import persona.core.contracts.ServiceTier
import persona.core.contracts.Session
import persona.core.domain.sort.canSend

/** One selectable speed tier in the model panel or mode sheet (web `lib/session-speed.ts`, #14495). */
data class SpeedOption(
    val id: String,
    val name: String = "",
    val description: String? = null,
)

/**
 * Live Agent speed helpers matching web `lib/session-speed.ts` (#14495):
 * - Older hubs omit `service_tiers`: [options] is empty, [canSwitch] is false, and nothing is sent.
 * - Older hubs that advertise only Fast keep Standard implicit.
 * - Native tier IDs (`default`, `priority`, `fast`, `ultrafast`, …) are preserved on the wire and always
 *   sent in their own standalone `POST …/modes {service_tier}` request.
 */
object SessionSpeed {
    const val STANDARD = "standard"
    const val FAST = "fast"
    const val ULTRAFAST = "ultrafast"
    private val order = listOf(STANDARD, FAST, ULTRAFAST)

    /** Normalizes a native wire `service_tier` (`default`, `priority`, `fast`, `ultrafast`, …) to its UI speed id. */
    fun speedId(tier: String?): String = when (val value = tier?.trim().orEmpty()) {
        "" -> ""
        "default" -> STANDARD
        "priority" -> FAST
        else -> value
    }

    /** Acknowledged live speed id (`standard`, `fast`, `ultrafast`, …), or null when unreported. */
    fun current(session: Session?): String? = speedId(session?.serviceTier).takeIf(String::isNotEmpty)

    /** Non-standard acknowledged speed shown on the pill (`fast`, `ultrafast`, …); null for Standard or unreported. */
    fun badge(session: Session?): String? = current(session)?.takeUnless { it == STANDARD }

    /** Advertised speed choices ordered Standard -> Fast -> Ultrafast -> other native tiers; empty when fewer than two. */
    fun options(tiers: List<ServiceTier>): List<SpeedOption> {
        if (tiers.isEmpty()) return emptyList()
        val choices = LinkedHashMap<String, SpeedOption>()
        choices[STANDARD] = SpeedOption(STANDARD)
        for (tier in tiers) {
            val rawId = tier.id.trim()
            if (rawId.isEmpty()) continue
            val id = speedId(rawId)
            choices[id] = SpeedOption(id, tier.name.trim(), tier.description?.trim()?.takeIf(String::isNotEmpty))
        }
        if (choices.size < 2) return emptyList()
        fun rank(id: String) = order.indexOf(id).let { if (it >= 0) it else order.size }
        return choices.values.sortedBy { rank(it.id) }
    }

    fun options(session: Session?): List<SpeedOption> = session?.let { options(it.serviceTiers) }.orEmpty()

    /** Start speed choices for a new conversation's model catalog (`standard` / `fast` / `ultrafast`, web `startSpeedOptions`). */
    fun startOptions(tiers: List<ServiceTier>): List<SpeedOption> =
        options(tiers).filter { it.id == STANDARD || it.id == FAST || it.id == ULTRAFAST }.takeIf { it.size > 1 }.orEmpty()

    /** Native wire `service_tier` to send with `POST /api/v1/assistant/conversations` for [speed]; null for Standard or unsupported. */
    fun startTier(tiers: List<ServiceTier>, speed: String?): String? {
        val normalized = speedId(speed)
        if (normalized.isEmpty() || normalized == STANDARD) return null
        if (startOptions(tiers).none { it.id == normalized }) return null
        return if (normalized == FAST) "priority" else normalized
    }

    /** Whether [session] can change speed right now: live, online, non-assistant, sendable, with >= 2 advertised tiers. */
    fun canSwitch(session: Session?): Boolean = session != null && !session.assistant && session.isLive &&
        session.agentState != AgentState.Offline && session.canSend && options(session).isNotEmpty()

    /** Whether an assistant [session] can change live speed right now via `POST …/modes {service_tier}`. */
    fun canSwitchAssistant(session: Session?): Boolean = session != null && session.assistant && session.isLive &&
        session.agentState != AgentState.Offline && session.canSend && options(session).isNotEmpty()

    /**
     * Native wire `service_tier` ID to send to `POST …/modes` for [speed], preserving the session's advertised native ID
     * (falling back to `"default"` when Standard is implicit). Null when unsupported or on an older hub.
     */
    fun nativeTier(session: Session, speed: String): String? {
        val normalized = speedId(speed)
        if (normalized.isEmpty() || options(session).none { it.id == normalized }) return null
        return session.serviceTiers.firstOrNull { speedId(it.id) == normalized }?.id?.takeIf(String::isNotBlank)
            ?: if (normalized == STANDARD) "default" else null
    }

    /**
     * Standalone speed step for an Agent [session]. Returns null on older hubs (empty `service_tiers`), offline/read-only
     * sessions, unsupported tiers, or when [always] is false and the target matches the session's current speed
     * (treating an unreported `service_tier` as implicit `standard`, so default `standard` is omitted).
     */
    fun step(session: Session, speed: String?, always: Boolean = false): ModeStep.Speed? {
        if (speed.isNullOrBlank() || !canSwitch(session)) return null
        return speedStep(session, speed, always)
    }

    /** Standalone speed step for a live Assistant [session] (`POST …/modes {service_tier}`). */
    fun assistantStep(session: Session, speed: String?, always: Boolean = false): ModeStep.Speed? {
        if (speed.isNullOrBlank() || !canSwitchAssistant(session)) return null
        return speedStep(session, speed, always)
    }

    private fun speedStep(session: Session, speed: String, always: Boolean): ModeStep.Speed? {
        val normalized = speedId(speed)
        val tier = nativeTier(session, normalized) ?: return null
        val now = current(session) ?: STANDARD
        if (!always && now == normalized) return null
        return ModeStep.Speed(tier)
    }
}
