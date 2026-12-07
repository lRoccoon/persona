package persona.core.domain.tasks

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.api.TodoHistoryPage
import persona.core.contracts.api.TodoListSnapshot
import persona.core.contracts.generated.TodoCounts
import persona.core.contracts.generated.TodoSharedBlocker

@OptIn(ExperimentalCoroutinesApi::class)
class TasksStoreTodoHistoryTest {
    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class Api : TasksApi {
        var snapshot = TodoListSnapshot(emptyList())
        var listReads = 0
        val historyReads = mutableListOf<TodoHistoryCursor>()
        val detailReads = mutableListOf<String>()
        var readPage: suspend (TodoHistoryCursor) -> TodoHistoryPage = { error("unexpected history read") }
        var detail: Todo? = null

        override suspend fun todos() = error("The store should read the list envelope")
        override suspend fun todoList(): TodoListSnapshot {
            listReads++
            return snapshot
        }
        override suspend fun todoHistory(cursor: TodoHistoryCursor): TodoHistoryPage {
            historyReads += cursor
            return readPage(cursor)
        }
        override suspend fun todo(id: String): Todo? {
            detailReads += id
            return detail?.takeIf { it.id == id }
        }
        override suspend fun feed(conversation: String, since: String?) = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private fun closed(id: String) = Todo(id, title = id, doneAt = "2026-10-01T12:00:00Z")

    @Test fun boundedWindowKeepsAllOpenRowsAndWholeListMetadataUntilHistoryIsRequested() = runTest {
        val api = Api()
        val open = (1..61).map { Todo("open-$it") }
        val recent = (1..50).map { closed("closed-$it") }
        val counts = TodoCounts(open = 61, needsYou = 5)
        val blockers = listOf(TodoSharedBlocker(key = "review", count = 2))
        val first = TodoHistoryCursor("assistant", "first")
        val second = TodoHistoryCursor("assistant", "second")
        api.snapshot = TodoListSnapshot(open + recent, counts, blockers, listOf(first))
        val older = closed("older")
        val cancelled = closed("cancelled").copy(doneBy = "cancelled")
        api.readPage = { cursor ->
            when (cursor) {
                first -> TodoHistoryPage(listOf(recent.last(), open.first(), Todo("open-from-newer-revision")), "second")
                second -> TodoHistoryPage(listOf(older, older, cancelled, closed("failed").copy(startError = "offline")))
                else -> error("unexpected cursor")
            }
        }
        val writes = mutableListOf<List<Todo>>()
        val cache = object : TodoCache {
            override suspend fun read(): List<Todo>? = null
            override suspend fun write(todos: List<Todo>) { writes += todos }
        }
        val store = TasksStore(api, Connection(), backgroundScope, cache)

        store.reloadTodos()
        runCurrent()
        assertEquals(open + recent, store.todos.value)
        assertEquals(TodoListMetadata(counts, blockers), store.todoListMetadata.value)
        assertEquals(setOf("assistant"), store.todoHistory.value.managers)
        assertTrue(api.historyReads.isEmpty())

        store.loadOlderTodos(setOf("assistant"))
        assertTrue(store.todoHistory.value.loading)
        runCurrent()
        assertEquals(listOf(first, second), api.historyReads)
        assertEquals(open + recent + listOf(older, cancelled), store.todos.value)
        assertEquals(open + recent, store.todoWindow.value)
        assertEquals(TodoListMetadata(counts, blockers), store.todoListMetadata.value)
        assertTrue(store.todoHistory.value.managers.isEmpty())
        assertEquals(listOf(open + recent), writes)

        store.reloadTodos()
        runCurrent()
        assertEquals(open + recent + listOf(older, cancelled), store.todos.value)
        assertTrue(store.todoHistory.value.managers.isEmpty())
    }

    @Test fun simultaneousLoadsUseOneManagerScopedRequestAndFailedCursorCanBeRetried() = runTest {
        val api = Api()
        val first = TodoHistoryCursor("assistant", "start")
        val other = TodoHistoryCursor("work", "start")
        val next = TodoHistoryCursor("work", "next")
        api.snapshot = TodoListSnapshot(listOf(Todo("open")), closedCursors = listOf(first, other))
        val release = CompletableDeferred<Unit>()
        api.readPage = { cursor ->
            when (cursor) {
                other -> { release.await(); TodoHistoryPage(emptyList(), "next") }
                next -> error("temporary failure")
                else -> error("cursor read for the wrong manager")
            }
        }
        val store = TasksStore(api, Connection(), backgroundScope)
        store.reloadTodos()
        runCurrent()
        store.loadOlderTodos(setOf("work"))
        store.loadOlderTodos(setOf("work"))
        runCurrent()
        assertEquals(listOf(other), api.historyReads)
        release.complete(Unit)
        runCurrent()
        assertEquals(listOf(other, next), api.historyReads)
        assertFalse(store.todoHistory.value.loading)
        assertEquals(setOf("work"), store.todoHistory.value.failedManagers)

        // A malformed repeated cursor cannot keep offering an endless retry after success.
        api.readPage = { TodoHistoryPage(listOf(closed("work-old")), "next") }
        store.loadOlderTodos(setOf("work"))
        runCurrent()
        assertEquals(listOf(other, next, next), api.historyReads)
        assertEquals(listOf("open", "work-old"), store.todos.value.map { it.id })
        assertEquals(setOf("assistant"), store.todoHistory.value.managers)
        assertTrue(store.todoHistory.value.failedManagers.isEmpty())
    }

    @Test fun refreshedWindowSupersedesHistoryAndDropsCursorWhenHubReturnsCompleteList() = runTest {
        val api = Api()
        val open = Todo("open")
        val recent = closed("recent")
        val old = closed("old")
        api.snapshot = TodoListSnapshot(listOf(open, recent), closedCursors = listOf(TodoHistoryCursor(null, "start")))
        val release = CompletableDeferred<Unit>()
        api.readPage = { release.await(); TodoHistoryPage(listOf(old)) }
        val store = TasksStore(api, Connection(), backgroundScope)
        store.reloadTodos()
        runCurrent()
        store.loadOlderTodos()
        runCurrent()

        // A push can reopen a historical row as the old page is still in flight.
        val reopened = old.copy(doneAt = null)
        api.snapshot = TodoListSnapshot(listOf(open, recent, reopened))
        store.reloadTodos()
        runCurrent()
        assertEquals(1, api.listReads)
        release.complete(Unit)
        runCurrent()
        assertEquals(listOf(open, recent, reopened), store.todos.value)
        assertEquals(TodoHistoryState(), store.todoHistory.value)
        store.loadOlderTodos()
        runCurrent()
        assertEquals(listOf(TodoHistoryCursor(null, "start")), api.historyReads)
    }

    @Test fun detailLinkLooksUpOnlyItsMissingRow() = runTest {
        val api = Api()
        val recent = closed("recent")
        val older = closed("older")
        api.snapshot = TodoListSnapshot(listOf(recent))
        api.detail = older
        val store = TasksStore(api, Connection(), backgroundScope)
        store.reloadTodos()
        runCurrent()
        assertEquals(recent, store.readTodo("recent"))
        assertEquals(older, store.readTodo("older"))
        assertEquals(older, store.readTodo("older"))
        assertEquals(listOf("older"), api.detailReads)
        assertEquals(listOf(recent), store.todoWindow.value)
        assertEquals(listOf(recent, older), store.todos.value)
        assertTrue(api.historyReads.isEmpty())
    }
}
