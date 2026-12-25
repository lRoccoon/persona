package persona.core.designsystem

import android.graphics.RectF
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.drawscope.drawIntoCanvas
import androidx.compose.ui.graphics.nativeCanvas
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import com.caverock.androidsvg.SVG
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONObject
import persona.core.designsystem.icons.PersonaIcons

internal val reactionNames = mapOf(
    "thumbs_up" to R.string.designsystem_reaction_thumbs_up,
    "ok" to R.string.designsystem_reaction_ok,
    "get" to R.string.designsystem_reaction_get,
    "done" to R.string.designsystem_reaction_done,
    "plus1" to R.string.designsystem_reaction_plus1,
    "no" to R.string.designsystem_reaction_no,
    "kiss" to R.string.designsystem_reaction_kiss,
    "yes" to R.string.designsystem_reaction_yes,
    "minus1" to R.string.designsystem_reaction_minus1,
    "thumbs_down" to R.string.designsystem_reaction_thumbs_down,
    "finger_heart" to R.string.designsystem_reaction_finger_heart,
    "heart" to R.string.designsystem_reaction_heart,
    "joy" to R.string.designsystem_reaction_joy,
    "clap" to R.string.designsystem_reaction_clap,
    "thanks" to R.string.designsystem_reaction_thanks,
)

internal class ReactionCatalog(assets: android.content.res.AssetManager) {
    private val catalog = JSONObject(assets.open("catalog.json").bufferedReader().use { it.readText() })
    private fun keys(group: String) = catalog.getJSONArray(group).let { array ->
        List(array.length()) { array.getString(it) }
    }
    val quick = keys("quick")
    val all = quick + keys("more")
    val icons = all.associateWith { name ->
        assets.open("$name.svg").use { SVG.getFromInputStream(it) }.apply {
            // The shared files declare 32 px. Scale their viewBox to the density-aware Compose canvas.
            setDocumentWidth("100%")
            setDocumentHeight("100%")
        }
    }
}

@Volatile private var loadedCatalog: ReactionCatalog? = null

@Composable
private fun reactionCatalog(): ReactionCatalog? {
    val assets = LocalContext.current.applicationContext.assets
    return produceState(loadedCatalog) {
        if (value == null) {
            value = withContext(Dispatchers.IO) {
                synchronized(reactionNames) { loadedCatalog ?: ReactionCatalog(assets).also { loadedCatalog = it } }
            }
        }
    }.value
}

@Composable
private fun ReactionGlyph(icon: SVG, modifier: Modifier) {
    Canvas(modifier) {
        drawIntoCanvas { canvas ->
            canvas.save()
            icon.renderToCanvas(canvas.nativeCanvas, RectF(0f, 0f, size.width, size.height))
            canvas.restore()
        }
    }
}

@Composable
fun MessageReactionPicker(owner: String?, onSelect: (String) -> Unit) {
    val catalog = reactionCatalog() ?: return
    var expanded by remember { mutableStateOf(false) }
    val keys = if (expanded) catalog.all else catalog.quick
    val palette = PersonaTheme.palette
    // A dropdown asks for intrinsic dimensions. Plain weighted rows support those queries
    // and keep the quick strip on one line even on narrow screens.
    val columns = if (expanded) 5 else 8
    Column(Modifier.width(Tokens.MinTouch.android * 8), horizontalAlignment = Alignment.CenterHorizontally) {
        keys.chunked(columns).forEach { row ->
            Row(Modifier.width(Tokens.MinTouch.android * columns)) {
                row.forEach { key ->
                    val label = stringResource(reactionNames.getValue(key))
                    Box(
                        Modifier.weight(1f).height(Tokens.MinTouch.android).clip(CircleShape)
                            .background(if (owner == key) palette.accentSoft else palette.surface)
                            .semantics { contentDescription = label }
                            .toggleable(value = owner == key, role = Role.Checkbox) { onSelect(key) },
                        contentAlignment = Alignment.Center,
                    ) {
                        ReactionGlyph(catalog.icons.getValue(key), Modifier.size(if (expanded) Tokens.Size.icon + Tokens.Space.s else Tokens.Size.icon))
                    }
                }
                if (!expanded) {
                    Box(Modifier.weight(1f).height(Tokens.MinTouch.android).clip(CircleShape).foldToggle(expanded) { expanded = true },
                        contentAlignment = Alignment.Center) {
                        JIcon(PersonaIcons.expand, stringResource(R.string.designsystem_reaction_expand), tint = palette.ink2)
                    }
                }
            }
        }
    }
}

@Composable
fun MessageReactionStrip(owner: String?, assistant: String?, pending: Boolean, onRemove: (() -> Unit)?) {
    if (owner !in reactionNames && assistant !in reactionNames) return
    val catalog = reactionCatalog() ?: return
    val pair = owner in reactionNames && assistant in reactionNames
    val palette = PersonaTheme.palette
    val removable = owner in reactionNames && onRemove != null
    Row(Modifier.alpha(if (pending) 0.75f else 1f).clip(CircleShape)
        .background(palette.surfaceOpaque).border(Tokens.Size.line, palette.line, CircleShape)) {
        listOf(owner, assistant).forEachIndexed { index, key ->
            val icon = catalog.icons[key] ?: return@forEachIndexed
            val who = stringResource(if (index == 0) R.string.designsystem_reaction_owner else R.string.designsystem_reaction_assistant)
            val label = who + " · " + stringResource(reactionNames.getValue(requireNotNull(key)))
            val tint = if (index == 0) palette.accentSoft else palette.done.tint
            Row(
                Modifier.background(if (pair) tint else palette.surfaceOpaque)
                    .semantics(mergeDescendants = true) { contentDescription = label }
                    .then(if (index == 0 && onRemove != null) {
                        Modifier.toggleable(value = true, role = Role.Checkbox) { onRemove() }
                            .widthIn(min = Tokens.MinTouch.android)
                    } else Modifier)
                    .then(if (removable) Modifier.heightIn(min = Tokens.MinTouch.android) else Modifier)
                    .padding(horizontal = if (pair) Tokens.Space.s else Tokens.Space.xs, vertical = Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs, Alignment.CenterHorizontally),
            ) {
                ReactionGlyph(icon, Modifier.size(Tokens.Size.iconXS))
                if (pair) Text(who, style = PersonaTheme.type.micro, color = palette.ink, maxLines = 1)
            }
        }
    }
}
