package persona.core.data

import androidx.room.Dao
import androidx.room.Entity
import androidx.room.Insert
import androidx.room.OnConflictStrategy
import androidx.room.Query
import androidx.room.withTransaction
import kotlinx.serialization.encodeToString
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ReactionCache
import persona.core.contracts.api.ReactionPage

/** A single replace publishes the entire generation. Cached permissions never grant writes. */
@Entity(tableName = "reaction_snapshots", primaryKeys = ["scope", "machine", "session", "manager"])
data class ReactionSnapshotRow(
    val scope: String,
    val machine: String,
    val session: String,
    val manager: String,
    val revision: Long,
    val json: String,
)

@Dao
interface ReactionsDao {
    @Query("SELECT * FROM reaction_snapshots WHERE scope=:scope AND machine=:machine AND session=:session AND manager=:manager")
    suspend fun snapshot(scope: String, machine: String, session: String, manager: String): ReactionSnapshotRow?

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun put(row: ReactionSnapshotRow)

    @Query("DELETE FROM reaction_snapshots WHERE scope=:scope AND machine=:machine AND session=:session AND (:manager IS NULL OR manager=:manager)")
    suspend fun clear(scope: String, machine: String, session: String, manager: String?)
}

internal class RoomReactionCache(
    private val database: ItemsDatabase,
    private val scope: String,
    private val key: SessionKey,
    private val manager: String,
) : ReactionCache {
    private val dao = database.reactions()

    override suspend fun read(): ReactionPage? =
        dao.snapshot(scope, key.machineId, key.sessionId, manager)?.let {
            JsonCodec.decodeFromString<ReactionPage>(it.json).copy(canWrite = false)
        }

    override suspend fun clear(history: String?) {
        database.withTransaction {
            // A stale pane can expire its own generation only. Access revocation clears all generations.
            if (history == null || read()?.history == history) {
                dao.clear(scope, key.machineId, key.sessionId, manager)
            }
        }
    }

    override suspend fun replace(page: ReactionPage) {
        require(page.nextCursor.isNullOrEmpty())
        val row = ReactionSnapshotRow(scope, key.machineId, key.sessionId, manager, page.revision,
            JsonCodec.encodeToString(page.copy(canWrite = false)))
        database.withTransaction {
            // Independent panes can finish their reads out of order, including across a history change.
            val history = database.items().cursor(scope, key.machineId, key.sessionId)?.history
            if (history != null && history != page.history) return@withTransaction
            val current = dao.snapshot(scope, key.machineId, key.sessionId, manager)
            if (current != null && current.revision > page.revision &&
                JsonCodec.decodeFromString<ReactionPage>(current.json).history == page.history) return@withTransaction
            dao.put(row)
        }
    }
}
