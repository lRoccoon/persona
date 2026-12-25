package persona.core.domain.tasks

import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import persona.core.contracts.Item
import persona.core.contracts.ProtocolCompatibility
import persona.core.contracts.stripToolResultTimestampHeaders
import persona.core.domain.injectedOf
import persona.core.domain.lines.isTurnInterrupt
import persona.core.domain.sourceOf

/** Only a complete, unambiguous round may hide its closing text. Re-evaluate after every page merge. */
internal fun silentReaction(
    items: List<Item>,
    results: Map<String, Item>,
    ambiguous: Set<String>,
    active: ActivePendingSignals?,
): Boolean {
    val opening = items.firstOrNull() ?: return false
    val source = sourceOf(opening) ?: return false
    val wake = source.reactionId?.takeIf(String::isNotBlank) ?: return false
    if (opening.role != "user" || opening.kind != "text" || source.kind != "reaction" || source.ownerVisible || opening.queued == true || !opening.from.isNullOrEmpty() ||
        roundSignal(items, results, active) == "owner") return false
    val calls = mutableSetOf<String>()
    var finished = false
    for (item in items) {
        val injected = injectedOf(item)
        if (injected?.level == "user" || injected?.state in setOf("limit_continue", "limit_fallback", "wake")) return false
        if (item.kind == "fold" || item.supervisionUser == true || item.modelRefusal != null || isTurnInterrupt(item) ||
            item.wake == true || item.isError == true || item.stored?.complete == false ||
            item !== opening && item.role == "user" && item.kind in setOf("text", "image")) return false
        if (item.kind == "tool_result" && item.toolUseId !in calls) return false
        if (item.kind != "tool_use") continue
        val id = item.toolUseId?.takeIf(String::isNotBlank) ?: return false
        if (finished || id in ambiguous || !calls.add(id) || active?.activeToolUseIds?.contains(id) == true) return false
        val result = results[id] ?: return false
        if (result !in items || result.fullSize != null || item.fullSize != null) return false
        val tool = reactionToolName(item.toolName) ?: return false
        val input = item.toolInput as? JsonObject
        if (item.toolInput != null && input == null || input?.containsKey("zz_persona_clipped") == true) return false
        val name = if (tool == "persona_tool_call" || tool == "persona_call") {
            if (input == null || input.keys.any { it !in setOf("name", "arguments", "query") }) return false
            if ("query" in input && (tool != "persona_call" || (input["query"] as? JsonPrimitive)?.isString != true)) return false
            val inner = (input["name"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim() ?: return false
            val arguments = input["arguments"]
            if (arguments != null && arguments !is JsonObject) return false
            if (arguments?.containsKey("owner_quote") == true || arguments?.containsKey("zz_persona_clipped") == true) return false
            reactionToolName(inner) ?: return false
        } else tool
        if (name.isBlank() || input?.containsKey("owner_quote") == true || blocksSilentReaction(name)) return false
        if (name != "message_react") continue
        val receipt = strictReceiptObject(stripToolResultTimestampHeaders(result.text.orEmpty())) ?: return false
        if (receipt["disposition"] != JsonPrimitive("silent")) continue
        if (receipt["reaction_id"] != JsonPrimitive(wake) ||
            listOf("noop", "downgraded").any { it in receipt && receipt[it] != JsonPrimitive(false) }) return false
        finished = true
    }
    return finished
}

private fun reactionToolName(raw: String?): String? {
    val name = personaBareToolName(raw) ?: return null
    val server = name.substringBefore('.', "").removePrefix("plugin_")
    return if (server in ProtocolCompatibility.personaServers) name.substringAfter('.') else name
}

private fun blocksSilentReaction(name: String): Boolean =
    name.contains("approval") || name.contains("decision") || name in setOf(
        "approve", "ui_confirm", "request_plan", "plan_start", "supervision_finish",
        "notify_user", "phone_notify", "ask_user", "urgent_call", "task_plan", "ask_escalate", "task_review",
        "persona_tool_call", "persona_call",
    )
