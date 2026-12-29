package persona.android.data

import persona.android.AppText
import persona.android.R
import android.app.Application
import android.util.Base64
import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.longPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import persona.android.di.ConnectionRuntime
import persona.core.contracts.GroupKeys
import persona.core.chatlist.*
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import persona.core.data.ScopedHubData
import persona.core.hub.HubChatTransport
import persona.feature.chat.ChatImageLoaders
import persona.feature.chat.ChatLocalStorage
import persona.feature.chat.ChatStorageSnapshot
import persona.feature.chat.scopedChatImageLoader
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.*
import kotlinx.serialization.json.*
import java.io.File
import java.io.IOException
import java.util.PriorityQueue

@OptIn(ExperimentalCoroutinesApi::class)
class ScopedChatStorage(application: Application, private val runtime: ConnectionRuntime, scope: CoroutineScope) : ChatLocalStorage {
    private val context = application.applicationContext
    private val imageLoaders = ChatImageLoaders()

    init {
        scope.launch {
            runtime.groups.collect { groups ->
                imageLoaders.retain(groups.mapNotNull { group ->
                    group.data?.let { data -> data.scope.path to data }
                }.toMap())
            }
        }
    }

    /** Reading positions live with the first group (its data outlives a change of the selected group). */
    override val localStorage = runtime.groups.map { groups -> groups.firstOrNull()?.data }.distinctUntilChanged().mapLatest { data ->
        data?.let { ChatStorageSnapshot(it.scope.path, ScopedChatAnchors.open(it)) }
    }.stateIn(scope, SharingStarted.Eagerly, null)

    override fun heldMessages(session: SessionKey): persona.core.contracts.api.HeldAgentActions? {
        val group = runtime.groupOf(session.machineId)?.takeIf { it.active } ?: return null
        return group.heldActions?.invoke(GroupKeys.rawKey(session))
    }

    override fun replyImages(session: SessionKey): Flow<persona.core.contracts.api.ReplyImageSource?> =
        runtime.groups.map { runtime.groupOf(session.machineId)?.let { group -> group.data?.let { group to it } } }
            .distinctUntilChanged().map { owner ->
                owner?.let { (group, data) ->
                    persona.core.hub.HubReplyImages(runtime.connectionFor(data)) { group.active && group.data === data }
                }
            }

    override fun imageLoader(session: SessionKey): coil3.ImageLoader? {
        val data = runtime.groupOf(session.machineId)?.data ?: return null
        return imageLoaders.get(data.scope.path, data) { scopedChatImageLoader(context, this, data.scope.path) }
    }

    /** Lets go of every pairing's decoded images; they are read from disk again when shown. */
    fun trimImages() = imageLoaders.trimMemory()

    /** Images are cached with the group the session belongs to. */
    override suspend fun imageFile(session: SessionKey, item: Item, width: Int, height: Int): File {
        val group = runtime.groupOf(session.machineId)
        val data = checkNotNull(group?.data) { AppText.get(R.string.app_error_pair_first) }
        val connection = runtime.connectionFor(data)
        val plain = GroupKeys.rawKey(session)
        return data.coroutineScope.async(Dispatchers.IO) {
            check(group.data === data && group.active) { AppText.get(R.string.app_error_switched) }
            data.cachedImage(plain, item.id, width, height) {
                item.image?.data?.takeIf(String::isNotBlank)?.let { Base64.decode(it, Base64.DEFAULT) }
                    ?: HubChatTransport(connection).image(plain, item.id)
            }
        }.await()
    }
}

/** Read from memory during first layout; serialize writes in the pairing's lifetime. */
internal class ScopedChatAnchors(
    private val path: String,
    private val scope: CoroutineScope,
    initial: Map<String, ChatReadingPosition>,
    private val persist: suspend (Map<String, ChatReadingPosition>) -> Unit,
) : ChatAnchorStore {
    private val positions = LinkedHashMap(initial)
    private val pending = mutableSetOf<String>()
    private var writing = false

    override fun read(key: ChatReadingKey) = synchronized(positions) { positions[key.conversation].takeIf { key.scope == path } }
    override fun write(key: ChatReadingKey, position: ChatReadingPosition) {
        if (key.scope != path || !scope.isActive) return
        synchronized(positions) {
            positions.keepRecent(key.conversation, position)?.let(pending::remove)
            pending += key.conversation
            startWriter()
        }
    }

    private fun startWriter() {
        if (writing) return
        writing = true
        scope.launch {
            var retryMs = FIRST_RETRY_MS
            while (isActive) {
                val batch = synchronized(positions) {
                    positions.filterKeys { it in pending }.also { pending.clear() }
                }
                try {
                    persist(batch)
                } catch (_: IOException) {
                    synchronized(positions) { batch.keys.filterTo(pending) { it in positions } }
                    delay(retryMs)
                    retryMs = (retryMs * 2).coerceAtMost(MAX_RETRY_MS)
                    continue
                }
                retryMs = FIRST_RETRY_MS
                synchronized(positions) {
                    if (pending.isEmpty()) { writing = false; return@launch }
                }
            }
        }
    }
    companion object {
        private const val LIMIT = 128
        private const val FIRST_RETRY_MS = 250L
        private const val MAX_RETRY_MS = 30_000L
        private val writeSequence = longPreferencesKey("reading_position_write_sequence")

        private fun <T> LinkedHashMap<String, T>.keepRecent(key: String, value: T): String? {
            remove(key)
            put(key, value)
            return if (size > LIMIT) keys.first().also { remove(it) } else null
        }

        suspend fun open(data: ScopedHubData) = open(data.scope.path, data.coroutineScope, data.readingPositions)

        suspend fun open(path: String, scope: CoroutineScope, store: DataStore<Preferences>): ScopedChatAnchors {
            val saved = try { store.data.first() } catch (_: IOException) { null }
            val initial = saved?.let(::recentPositions).orEmpty()
            val anchors = ScopedChatAnchors(path, scope, initial) { batch ->
                store.edit { prefs ->
                    var sequence = prefs[writeSequence] ?: 0L
                    for ((key, position) in batch) prefs[stringPreferencesKey(key)] = encode(position, ++sequence)
                    prefs[writeSequence] = sequence
                    if (prefs.asMap().size > LIMIT + 1) {
                        val keep = recentPositions(prefs).keys
                        prefs.asMap().keys.filter { it != writeSequence && it.name !in keep }.forEach { prefs.remove(it) }
                    }
                }
            }
            if (saved != null && saved.asMap().size > LIMIT + (if (writeSequence in saved) 1 else 0)) {
                synchronized(anchors.positions) { anchors.startWriter() }
            }
            return anchors
        }

        private data class SavedPosition(val conversation: String, val sequence: Long, val position: ChatReadingPosition)

        private fun recentPositions(prefs: Preferences): Map<String, ChatReadingPosition> {
            val recent = PriorityQueue(compareBy<SavedPosition> { it.sequence }.thenBy { it.conversation })
            for ((key, raw) in prefs.asMap()) {
                if (raw !is String) continue
                val position = try {
                    val value = JsonCodec.parseToJsonElement(raw).jsonObject
                    SavedPosition(key.name, value["sequence"]?.jsonPrimitive?.longOrNull ?: 0L, decode(value))
                } catch (_: IllegalArgumentException) { continue }
                recent.add(position)
                if (recent.size > LIMIT) recent.remove()
            }
            return buildMap {
                while (recent.isNotEmpty()) {
                    val saved = recent.remove()
                    put(saved.conversation, saved.position)
                }
            }
        }
        private fun encode(position: ChatReadingPosition, sequence: Long) = buildJsonObject {
            put("sequence", sequence)
            position.rowId?.let { put("row", it) }
            put("offset", position.offsetPx); put("end", position.followsEnd)
            put("expanded", JsonArray(position.expanded.map(::JsonPrimitive)))
        }.toString()
        private fun decode(value: JsonObject): ChatReadingPosition {
            return ChatReadingPosition(value["row"]?.jsonPrimitive?.contentOrNull,
                value["offset"]?.jsonPrimitive?.intOrNull ?: 0,
                value["end"]?.jsonPrimitive?.booleanOrNull ?: true,
                (value["expanded"] as? JsonArray).orEmpty().map { it.jsonPrimitive.content }.toSet())
        }
    }
}
