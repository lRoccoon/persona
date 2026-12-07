package persona.feature.chat

import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.layout.LayoutCoordinates
import androidx.compose.ui.layout.onGloballyPositioned
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.withTimeoutOrNull
import persona.core.chatlist.ChatListState
import persona.core.chatlist.holdPosition
import kotlin.math.roundToInt

/** Selecting uses one real SelectionContainer, including words outside the visible lazy window.
 * Translate the reading position between a tile and the equivalent location in that container. */
@Stable
internal class ReplySelectionGeometry {
    var listCoordinates: LayoutCoordinates? = null
    var selection: Selection? = null

    class Selection(val key: String, val initialOffset: Int?) {
        val children = linkedMapOf<String, LayoutCoordinates>()
        val laidOut = kotlinx.coroutines.flow.MutableStateFlow(false)
    }

    fun relativeY(coordinates: LayoutCoordinates): Float? {
        val list = listCoordinates?.takeIf { it.isAttached } ?: return null
        if (!coordinates.isAttached) return null
        return list.localPositionOf(coordinates, Offset.Zero).y
    }
}

internal fun Modifier.trackReplySelection(geometry: ReplySelectionGeometry?, key: String?): Modifier {
    if (geometry == null || key == null) return this
    return onGloballyPositioned { coordinates ->
        geometry.selection?.let {
            it.children[key] = coordinates
            if (key == it.key) it.laidOut.value = true
        }
    }
}

@Composable
internal fun rememberReplySelectionGeometry(
    chatList: ChatListState, key: String?, keys: List<String>, onFreeze: () -> Unit,
): ReplySelectionGeometry {
    val geometry = remember(chatList) { ReplySelectionGeometry() }
    val currentKeys = rememberUpdatedState(keys)
    val freeze = rememberUpdatedState(onFreeze)
    val list = chatList.list
    val entering = remember(key) {
        key?.let { id ->
            val offset = Snapshot.withoutReadObservation { list.tileTop(id) }
            ReplySelectionGeometry.Selection(id, offset)
        }
    }
    val leaving = remember(key) {
        if (key == null) geometry.selection?.children?.entries?.mapNotNull { (tile, coordinates) ->
            val top = geometry.relativeY(coordinates) ?: return@mapNotNull null
            val bottom = top + coordinates.size.height
            val height = geometry.listCoordinates?.size?.height ?: 0
            if (bottom > 0 && top < height) Triple(tile, top, bottom) else null
        }?.minByOrNull { it.second }
        else null
    }
    SideEffect { geometry.selection = entering }
    LaunchedEffect(entering) {
        if (entering == null) {
            if (leaving != null) {
                val (tile, _, bottom) = leaving
                val index = currentKeys.value.indexOf(tile)
                if (index >= 0) {
                    val offset = bottom.roundToInt() - list.layoutInfo.viewportSize.height + list.layoutInfo.beforeContentPadding
                    list.scrollToItem(index, offset)
                }
            }
            return@LaunchedEffect
        }
        val target = entering.initialOffset ?: return@LaunchedEffect
        if (chatList.followsEnd) {
            chatList.holdPosition()
            freeze.value()
        }
        if (list.layoutInfo.visibleItemsInfo.none { it.key == entering.key }) {
            val index = currentKeys.value.indexOf(entering.key)
            if (index >= 0) list.scrollToItem(index)
        }
        withTimeoutOrNull(1_000) { entering.laidOut.first { it } } ?: return@LaunchedEffect
        val child = entering.children[entering.key] ?: return@LaunchedEffect
        val placed = geometry.relativeY(child) ?: return@LaunchedEffect
        list.scrollBy(target - placed)
    }
    return geometry
}

private fun LazyListState.tileTop(key: String): Int? {
    val info = layoutInfo
    val item = info.visibleItemsInfo.firstOrNull { it.key == key } ?: return null
    return info.viewportSize.height - info.beforeContentPadding - item.offset - item.size
}
