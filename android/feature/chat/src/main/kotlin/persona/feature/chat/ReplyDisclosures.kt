package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf

/** Sparse state for expanded block controls, shared by the lazy rows and the selectable message. */
internal class ReplyDisclosures(private val state: MutableMap<String, Long>, private val prefix: String) {
    operator fun get(control: String): Long? = state["$prefix/$control"]

    fun open(control: String, signature: Long) {
        state["$prefix/$control"] = signature
    }

    fun close(control: String) {
        state.remove("$prefix/$control")
    }
}

internal val LocalReplyDisclosures = staticCompositionLocalOf<ReplyDisclosures?> { null }

internal class ReplyDisclosure(val open: Boolean, val setOpen: (Boolean) -> Unit)

@Composable
internal fun rememberReplyDisclosure(control: String?, content: String? = null): ReplyDisclosure {
    val disclosures = LocalReplyDisclosures.current
    if (disclosures == null || control == null) {
        var open by rememberSaveable(content) { mutableStateOf(false) }
        return ReplyDisclosure(open) { open = it }
    }
    val stored = disclosures[control]
    // Most blocks never expand. Hash the text only for a disclosure the user opened, and retain just the signature.
    val current = if (stored == null) null else remember(content) { content.disclosureSignature() }
    if (stored != null && stored != current) SideEffect {
        if (disclosures[control] == stored) disclosures.close(control)
    }
    return ReplyDisclosure(stored != null && stored == current) { open ->
        if (open) disclosures.open(control, current ?: content.disclosureSignature())
        else disclosures.close(control)
    }
}

/** FNV-1a over the code's UTF-16 units is enough to detect ordinary edits without keeping the code in UI state. */
private fun String?.disclosureSignature(): Long {
    if (this == null) return 0L
    var hash = -3750763034362895579L
    for (character in this) hash = (hash xor character.code.toLong()) * 1099511628211L
    return hash
}
