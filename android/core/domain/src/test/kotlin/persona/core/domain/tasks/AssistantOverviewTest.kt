package persona.core.domain.tasks

import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Supervision
import persona.core.contracts.TaskProgress
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import java.time.Instant
import persona.core.contracts.PlanTask
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskStartQueue
import persona.core.contracts.TodoOrphaned
import persona.core.contracts.WorkState
import persona.core.contracts.TodoPRStatus
import persona.core.contracts.generated.TodoID
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind

class AssistantOverviewTest {
    private val now = persona.core.contracts.parseTime("2026-11-29T07:05:00Z")!!.toEpochMilli()
    private val recent = "2026-11-29T07:00:00Z"
    private val earlier = "2026-11-29T06:00:00Z"

    @Test
    fun `Todo contract deserializes part_of, after, and kind losslessly and defaults when absent`() {
        val json = Json { ignoreUnknownKeys = true }
        val decoded = json.decodeFromString(
            Todo.serializer(),
            """{"id":"t-child","title":"Step 2","kind":"concern","part_of":"t-root","after":["t-step-1","t-step-0"]}""",
        )
        assertEquals("t-root", decoded.partOf)
        assertEquals(listOf("t-step-1", "t-step-0"), decoded.after)
        assertEquals("concern", decoded.kind)

        val legacy = json.decodeFromString(Todo.serializer(), """{"id":"t-legacy","title":"Legacy"}""")
        assertEquals(null, legacy.partOf)
        assertEquals(emptyList<String>(), legacy.after)
        assertEquals("", legacy.kind)
    }

    @Test
    fun `rolls up multi-level partOf children including done siblings into top-level concern and computes progress`() {
        val concern = Todo(id = "c-release", title = "Release v2", kind = "concern", createdAt = earlier, updatedAt = earlier)
        val mid = Todo(id = "t-mid", title = "Android track", partOf = "c-release", createdAt = earlier, updatedAt = earlier)
        val doneChild = Todo(id = "t-done", title = "Prepare build", partOf = "t-mid", doneAt = recent, createdAt = earlier, updatedAt = recent)
        val cancelledChild = Todo(id = "t-cancel", title = "Dropped step", partOf = "c-release", doneAt = recent, cancelledAt = recent, createdAt = earlier)
        val activeAgent = TodoAgent(machineId = "box", sessionId = "ses_worker1234", title = "Release worker")
        val activeChild = Todo(
            id = "t-active",
            title = "Run UI verification",
            partOf = "t-mid",
            agents = listOf(activeAgent),
            supervision = Supervision(progress = TaskProgress(text = "Running Compose checks session_id=ses_worker1234")),
            createdAt = recent,
            updatedAt = recent,
        )
        val orphan = Todo(id = "t-orphan", title = "Triage crash log", createdAt = recent, updatedAt = recent)

        val session = Session(machineId = "box", sessionId = "ses_worker1234", title = "Release worker", state = "working", status = "working")
        val sessions = mapOf(session.key to session)

        val running = listOf(
            RunningEntry.Task(activeChild, TriageStatus.Working),
            RunningEntry.Task(orphan, TriageStatus.Working),
        )
        val overview = buildRunningOverview(
            running = running,
            allTodos = listOf(concern, mid, doneChild, cancelledChild, activeChild, orphan),
            lookup = { sessions[it] },
            now = now,
        )

        assertEquals(2, overview.activeItems.size)
        assertEquals(0, overview.externalItems.size)

        val releaseItem = overview.activeItems.first { it.id == "c-release" }
        assertEquals("Release v2", releaseItem.title)
        // Non-cancelled children under c-release: mid (open), doneChild (done), activeChild (open) -> 1 / 3
        assertEquals(1, releaseItem.doneCount)
        assertEquals(3, releaseItem.totalCount)
        assertEquals(1f / 3f, releaseItem.ratio, 0.001f)
        assertTrue(releaseItem.active)

        val summary = releaseItem.summary as OverviewSummary.ActiveChild
        assertEquals("Run UI verification", summary.childTitle)
        assertEquals("Running Compose checks", summary.text)

        val activeStep = releaseItem.steps.first { it.todo.id == "t-active" }
        assertEquals(SessionKey("box", "ses_worker1234"), activeStep.agentKey)
        assertEquals("Release worker", activeStep.agentTitle)

        val orphanItem = overview.activeItems.first { it.id == "t-orphan" }
        assertEquals("Triage crash log", orphanItem.title)
        assertEquals(1, orphanItem.steps.size)
    }

    @Test
    fun `protects against partOf cycles and self-references`() {
        val a = Todo(id = "a", title = "Cycle A", partOf = "b", createdAt = recent)
        val b = Todo(id = "b", title = "Cycle B", partOf = "a", createdAt = recent)
        val self = Todo(id = "self", title = "Self Loop", partOf = "self", createdAt = recent)

        val byId = listOf(a, b, self).associateBy { it.id }
        assertEquals("b", resolveTopLevelOpenRoot(a, byId).id)
        assertEquals("self", resolveTopLevelOpenRoot(self, byId).id)

        val overview = buildRunningOverview(
            running = listOf(
                RunningEntry.Task(a, TriageStatus.Working),
                RunningEntry.Task(self, TriageStatus.Working),
            ),
            allTodos = listOf(a, b, self),
            lookup = { null },
            now = now,
        )
        assertEquals(2, overview.activeItems.size)
    }

    @Test
    fun `prioritizes after prerequisite title over PR status and notes`() {
        val root = Todo(id = "r1", title = "Ship API", notes = "First note line\nSecond line", createdAt = earlier)
        val prereq = Todo(id = "p1", title = "Land schema migration", createdAt = earlier)
        val blockedChild = Todo(
            id = "c1",
            title = "Deploy service",
            partOf = "r1",
            after = listOf("p1"),
            prUrl = "https://github.com/org/repo/pull/1",
            prStatus = TodoPRStatus(url = "https://github.com/org/repo/pull/1", state = "open", conflicts = true, checkedAt = recent),
            createdAt = recent,
        )

        val overview = buildRunningOverview(
            running = listOf(RunningEntry.Task(blockedChild, TriageStatus.NotStarted)),
            allTodos = listOf(root, prereq, blockedChild),
            lookup = { null },
            now = now,
        )
        val item = (overview.activeItems + overview.externalItems).single()
        val summary = item.summary as OverviewSummary.WaitingAfter
        assertEquals(listOf("Land schema migration"), summary.titles)
    }

    @Test
    fun `routes passive external PR and parked items into externalItems while keeping standalone agents`() {
        val prTask = Todo(
            id = "t-pr",
            title = "Upstream refactor",
            prUrl = "https://github.com/org/repo/pull/99",
            prStatus = TodoPRStatus(url = "https://github.com/org/repo/pull/99", state = "open", review = "required", checkedAt = recent),
            createdAt = recent,
            updatedAt = recent,
        )
        val parkedTask = Todo(
            id = "t-parked",
            title = "Wait for partner reply",
            notes = "Follow up next week",
            supervision = Supervision(state = "parked"),
            wait = TodoWait(kind = TodoWaitKind.Parked, reason = "Waiting on partner sign-off"),
            createdAt = earlier,
            updatedAt = earlier,
        )
        val noteOnlyTask = Todo(
            id = "t-note",
            title = "Draft architecture doc",
            origin = "main",
            notes = "Outline caching strategy\nMore details",
            createdAt = recent,
            updatedAt = recent,
        )
        val standalone = Session(machineId = "box", sessionId = "manual-1", title = "Inspect logs", state = "working", status = "working")

        val overview = buildRunningOverview(
            running = listOf(
                RunningEntry.Task(prTask, TriageStatus.NotStarted),
                RunningEntry.Task(parkedTask, TriageStatus.NotStarted),
                RunningEntry.Task(noteOnlyTask, TriageStatus.NotStarted),
                RunningEntry.Agent(standalone),
            ),
            allTodos = listOf(prTask, parkedTask, noteOnlyTask),
            lookup = { null },
            now = now,
        )

        assertEquals(listOf("t-note"), overview.activeItems.map { it.id })
        assertTrue(overview.queuedItems.isEmpty())
        assertFalse(overview.activeItems.single().active)
        assertEquals(OverviewSummary.NoteLine("Outline caching strategy"), overview.activeItems.single().summary)

        assertEquals(2, overview.externalItems.size)
        val prItem = overview.externalItems.first { it.id == "t-pr" }
        assertTrue(prItem.passiveExternal)
        assertFalse(prItem.active)
        assertEquals(OverviewSummary.ExternalPr(TodoRestStatus.PrInReview), prItem.summary)

        val parkedItem = overview.externalItems.first { it.id == "t-parked" }
        assertTrue(parkedItem.passiveExternal)
        assertEquals(OverviewSummary.ExternalWait("Waiting on partner sign-off", parkedTask.wait), parkedItem.summary)

        assertEquals(1, overview.standaloneAgents.size)
        assertEquals("manual-1", overview.standaloneAgents.single().session.sessionId)
        assertEquals(2, overview.activeCount)
        assertEquals(0, overview.queuedCount)
        assertEquals(2, overview.externalCount)
    }

    @Test
    fun `indexPendingCards ignores display mirrors and normalizes group-suffixed keys for overview classification`() {
        val groupedMachine = GroupKeys.machine("box", "g12345678")
        val prSession = Session(machineId = "box", sessionId = "pr-agent", title = "PR worker", state = "idle", status = "done")
        val prTask = Todo(
            id = "t-pr-mirror",
            title = "Wait on upstream merge",
            prUrl = "https://github.com/org/repo/pull/101",
            prStatus = TodoPRStatus(url = "https://github.com/org/repo/pull/101", state = "open", review = "required", checkedAt = recent),
            agents = listOf(TodoAgent(machineId = "box", sessionId = "pr-agent", title = "PR worker", linkedAt = recent)),
            createdAt = recent,
            updatedAt = recent,
        )
        val mirrorCard = Interaction(
            id = "ix-mirror",
            machineId = groupedMachine,
            sessionId = "pr-agent",
            kind = "permission",
            delegating = false,
            mirrorOf = "ix-origin",
            createdAt = recent,
        )
        val supervisorHeldGrouped = Interaction(
            id = "ix-held",
            machineId = groupedMachine,
            sessionId = "sup-agent",
            kind = "permission",
            delegating = true,
            createdAt = recent,
        )
        val heldSession = Session(machineId = "box", sessionId = "sup-agent", title = "Held worker", state = "needs_you", status = "blocked")
        val heldTask = Todo(
            id = "t-held-grouped",
            title = "Supervisor held grouped task",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "sup-agent", title = "Held worker", linkedAt = recent)),
            createdAt = recent,
            updatedAt = recent,
        )

        val pending = indexPendingCards(listOf(mirrorCard, supervisorHeldGrouped))
        val sessions = mapOf(prSession.key to prSession, heldSession.key to heldSession)

        val overview = buildRunningOverview(
            running = listOf(
                RunningEntry.Task(prTask, TriageStatus.FollowUp),
                RunningEntry.Task(heldTask, TriageStatus.Working, supervisorHandling = true),
            ),
            allTodos = listOf(prTask, heldTask),
            lookup = { sessions[GroupKeys.rawKey(it)] },
            now = now,
            pendingCards = pending,
        )

        // Display mirror must not taint prTask into NeedsYou or eject it from externalItems
        assertEquals(1, overview.externalItems.size)
        assertEquals("t-pr-mirror", overview.externalItems.single().id)
        assertEquals(OverviewSummary.ExternalPr(TodoRestStatus.PrInReview), overview.externalItems.single().summary)

        // Group-suffixed supervisor-held card must normalize via GroupKeys.rawKey and keep heldTask active
        assertEquals(1, overview.activeItems.size)
        assertEquals("t-held-grouped", overview.activeItems.single().id)
        assertTrue(overview.activeItems.single().active)
    }

    @Test
    fun `Todo contract deserializes prerequisite_blockers and view reason queued losslessly`() {
        val json = Json { ignoreUnknownKeys = true }
        val decoded = json.decodeFromString(
            Todo.serializer(),
            """{"id":"t-queued","title":"Queued step","prerequisite_blockers":["t-dep-1"],"view":{"section":"waiting","reason":"queued"}}""",
        )
        assertEquals(listOf("t-dep-1"), decoded.prerequisiteBlockers)
        assertEquals(TodoListSection.Waiting, decoded.view?.section)
        assertEquals(TodoReason.Queued, decoded.view?.reason)

        val legacy = json.decodeFromString(Todo.serializer(), """{"id":"t-old","title":"Old"}""")
        assertEquals(null, legacy.prerequisiteBlockers)
        assertEquals(null, legacy.view)
    }

    @Test
    fun `classifies queued tasks in overview and details with strict state boundaries and after hints`() {
        val workerSession = Session(
            machineId = "box",
            sessionId = "ses_active",
            title = "Active worker",
            state = "working",
            status = "working",
        )
        val bgWaitingSession = Session(
            machineId = "box",
            sessionId = "ses_bg_wait",
            title = "Timer worker",
            state = "working",
            status = "working",
            backgroundWorking = true,
        )
        val activeTask = Todo(
            id = "t-active",
            title = "Build core package",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "ses_active", title = "Active worker")),
            createdAt = recent,
            updatedAt = recent,
        )
        val bgWaitingTask = Todo(
            id = "t-bg-wait",
            title = "Wait on CI timer",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "ses_bg_wait", title = "Timer worker")),
            createdAt = recent,
            updatedAt = recent,
        )
        val queuedAfterTask = Todo(
            id = "t-queued-after",
            title = "Run integration tests",
            after = listOf("t-active"),
            createdAt = recent,
            updatedAt = recent,
        )
        val undispatchedTask = Todo(
            id = "t-undispatched",
            title = "Publish release notes",
            createdAt = earlier,
            updatedAt = earlier,
        )
        val queuedServerViewTask = Todo(
            id = "t-queued-view",
            title = "Server queued item",
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Queued),
            createdAt = earlier,
            updatedAt = earlier,
        )
        val needsStartViewTask = Todo(
            id = "t-needs-start-view",
            title = "Proposed plan task",
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.StepsProposed),
            createdAt = recent,
            updatedAt = recent,
        )
        val needsStartPlanTask = Todo(
            id = "t-needs-start-plan",
            title = "Open plan task",
            planId = "plan-open",
            createdAt = recent,
            updatedAt = recent,
        )
        val parkedTask = Todo(
            id = "t-parked",
            title = "Wait for approval",
            supervision = Supervision(state = "parked"),
            wait = TodoWait(kind = TodoWaitKind.ExternalEvent, reason = "Waiting on review"),
            createdAt = earlier,
            updatedAt = earlier,
        )
        val orphanedTask = Todo(
            id = "t-orphaned",
            title = "Disconnected task",
            orphaned = TodoOrphaned(reason = "offline", since = earlier),
            createdAt = earlier,
            updatedAt = earlier,
        )

        val openPlan = TaskPlan(id = "plan-open", conversation = "main", state = "open")
        val sessions = mapOf(workerSession.key to workerSession, bgWaitingSession.key to bgWaitingSession)
        val allTodos = listOf(
            activeTask,
            bgWaitingTask,
            queuedAfterTask,
            undispatchedTask,
            queuedServerViewTask,
            needsStartViewTask,
            needsStartPlanTask,
            parkedTask,
            orphanedTask,
        )
        val running = listOf(
            RunningEntry.Task(activeTask, TriageStatus.Working),
            RunningEntry.Task(bgWaitingTask, TriageStatus.Waiting, waiting = true),
            RunningEntry.Task(queuedAfterTask, TriageStatus.NotStarted),
            RunningEntry.Task(undispatchedTask, TriageStatus.NotStarted),
            RunningEntry.Task(queuedServerViewTask, TriageStatus.FollowUp),
            RunningEntry.Task(needsStartViewTask, TriageStatus.NotStarted),
            RunningEntry.Task(needsStartPlanTask, TriageStatus.NotStarted),
            RunningEntry.Task(parkedTask, TriageStatus.NotStarted),
            RunningEntry.Task(orphanedTask, TriageStatus.NotStarted),
        )

        val overview = buildRunningOverview(
            running = running,
            allTodos = allTodos,
            lookup = { sessions[it] },
            now = now,
            plans = listOf(openPlan),
        )

        assertEquals(2, overview.queuedCount)
        assertEquals(
            setOf("t-queued-after", "t-queued-view"),
            overview.queuedItems.map { it.id }.toSet(),
        )
        assertTrue(overview.queuedItems.all { it.queued && !it.active && !it.passiveExternal })
        val afterItem = overview.queuedItems.first { it.id == "t-queued-after" }
        assertEquals(listOf("Build core package"), afterItem.waitingOnTitles)
        assertEquals(OverviewSummary.WaitingAfter(listOf("Build core package")), afterItem.summary)

        assertEquals(1, overview.externalCount)
        assertEquals(listOf("t-parked"), overview.externalItems.map { it.id })

        assertEquals(
            setOf("t-active", "t-bg-wait", "t-needs-start-view", "t-needs-start-plan", "t-orphaned"),
            overview.activeItems.map { it.id }.toSet(),
        )
        assertEquals(listOf("t-undispatched"), overview.notStarted.map { it.todo.id })
        assertEquals(TriageStatus.NotStarted, overview.notStarted.single().status)

        val details = partitionRunningDetails(
            running = running,
            allTodos = allTodos,
            lookup = { sessions[it] },
            now = now,
            plans = listOf(openPlan),
        )
        assertEquals(2, details.queued.size)
        assertEquals(
            setOf("t-queued-after", "t-queued-view"),
            details.queued.map { it.entry.todo.id }.toSet(),
        )
        assertEquals(listOf("t-undispatched"), details.notStarted.map { it.todo.id })
        assertEquals(TriageStatus.NotStarted, details.notStarted.single().status)
        assertEquals(
            listOf("Build core package"),
            details.queued.first { it.entry.todo.id == "t-queued-after" }.waitingOnTitles,
        )
        assertEquals(running.size, details.active.size + details.queued.size + details.notStarted.size)
    }

    @Test
    fun `blocker IDs keep a task queued without a display title`() {
        val blocker = Todo(id = "t-dep", title = " ", createdAt = recent, updatedAt = recent)
        val legacy = Todo(id = "t-legacy", title = "Run checks", after = listOf(blocker.id), createdAt = recent, updatedAt = recent)
        val projected = legacy.copy(id = "t-projected", after = emptyList(), prerequisiteBlockers = listOf("t-not-in-inventory"))
        assertTrue(unmetPrerequisiteTitles(legacy, mapOf(blocker.id to blocker)).isEmpty())
        assertTrue(isQueuedTodo(legacy, byId = mapOf(blocker.id to blocker), lookup = { null }, now = now))
        assertFalse(isQueuedTodo(legacy, lookup = { null }, now = now))
        assertTrue(isQueuedTodo(projected, lookup = { null }, now = now))
    }

    @Test
    fun `48h shelved tasks stay excluded from running queued counts and active concerns retain queued child steps`() {
        val staleIso = Instant.ofEpochMilli(now - SHELVE_AFTER_MS - 3_600_000L).toString()
        val shelvedTodo = Todo(
            id = "t-shelved",
            title = "Old untouched task",
            origin = "main",
            createdAt = staleIso,
            updatedAt = staleIso,
        )
        val concern = Todo(
            id = "c-main",
            title = "Ship feature",
            kind = "concern",
            origin = "main",
            createdAt = recent,
            updatedAt = recent,
        )
        val workerSession = Session(
            machineId = "box",
            sessionId = "ses_step1",
            title = "Step 1 worker",
            state = "working",
            status = "working",
            updatedAt = recent,
        )
        val activeStep = Todo(
            id = "t-step-1",
            title = "Implement backend",
            partOf = "c-main",
            origin = "main",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "ses_step1", title = "Step 1 worker")),
            createdAt = recent,
            updatedAt = recent,
        )
        val queuedStep = Todo(
            id = "t-step-2",
            title = "Wire Android UI",
            partOf = "c-main",
            origin = "main",
            after = listOf("t-step-1"),
            createdAt = recent,
            updatedAt = recent,
        )

        val todos = listOf(shelvedTodo, concern, activeStep, queuedStep)
        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = todos,
            sessions = listOf(workerSession),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )

        assertEquals(listOf("t-shelved"), entries.shelved.filterIsInstance<RunningEntry.Task>().map { it.todo.id })
        assertFalse(entries.running.any { it is RunningEntry.Task && it.todo.id == "t-shelved" })

        val overview = buildRunningOverview(
            running = entries.running,
            allTodos = todos,
            lookup = { if (it == workerSession.key) workerSession else null },
            now = now,
        )
        // Concern stays active (step 1 is running), queuedCount == 0, shelved is not counted
        assertEquals(1, overview.activeCount)
        assertEquals(0, overview.queuedCount)
        assertEquals(0, overview.externalCount)
        val concernItem = overview.activeItems.single()
        val step2 = concernItem.steps.first { it.todo.id == "t-step-2" }
        assertTrue(step2.queued)
        assertEquals(listOf("Implement backend"), step2.waitingOnTitles)
    }

    @Test
    fun `end-to-end internal prerequisite with todo_handoff wait and parked view stays queued rather than external`() {
        val worker = Session(
            machineId = "box",
            sessionId = "ses_schema",
            title = "Schema worker",
            state = "working",
            status = "working",
            updatedAt = recent,
        )
        val prereq = Todo(
            id = "t-prereq",
            title = "Finish schema migration",
            origin = "main",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "ses_schema", title = "Schema worker")),
            createdAt = recent,
            updatedAt = recent,
        )
        val internalBlocked = Todo(
            id = "t-handoff-blocked",
            title = "Wire client decoder",
            origin = "main",
            prerequisiteBlockers = listOf("t-prereq"),
            supervision = Supervision(state = "parked"),
            wait = TodoWait(kind = TodoWaitKind.TodoHandoff, handoffTodoId = TodoID("t-prereq"), reason = "Waiting on Finish schema migration"),
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Parked),
            createdAt = recent,
            updatedAt = recent,
        )

        val todos = listOf(prereq, internalBlocked)
        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = todos,
            sessions = listOf(worker),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )

        val lookup = { key: SessionKey -> if (key == worker.key) worker else null }
        val overview = buildRunningOverview(entries.running, todos, lookup, now = now)
        val details = partitionRunningDetails(entries.running, todos, lookup, now = now)

        assertEquals(1, overview.activeCount)
        assertEquals(listOf("t-prereq"), overview.activeItems.map { it.id })
        assertEquals(1, overview.queuedCount)
        assertEquals(listOf("t-handoff-blocked"), overview.queuedItems.map { it.id })
        assertEquals(listOf("Finish schema migration"), overview.queuedItems.single().waitingOnTitles)
        assertEquals(0, overview.externalCount)

        assertEquals(listOf("t-handoff-blocked"), details.queued.map { it.entry.todo.id })
        assertEquals(listOf("Finish schema migration"), details.queued.single().waitingOnTitles)
    }

    @Test
    fun `end-to-end started plan with PlanTask queue admission slot routes to queued without synthetic view`() {
        val queuedSlotTodo = Todo(
            id = "t-slot-queued",
            title = "Run nightly verification",
            origin = "main",
            planId = "plan-started-1",
            createdAt = recent,
            updatedAt = recent,
        )
        val startedPlan = TaskPlan(
            id = "plan-started-1",
            conversation = "main",
            state = "started",
            tasks = listOf(
                PlanTask(
                    title = "Run nightly verification",
                    todoId = "t-slot-queued",
                    queue = TaskStartQueue(
                        key = "admission_launcher_group_full",
                        reason = "Waiting for an available launcher slot",
                    ),
                ),
            ),
        )

        val todos = listOf(queuedSlotTodo)
        val plans = listOf(startedPlan)
        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = todos,
            sessions = emptyList(),
            interactions = emptyList(),
            plans = plans,
            feed = emptyList(),
            now = now,
        )

        val overview = buildRunningOverview(entries.running, todos, { null }, now = now, plans = plans)
        val details = partitionRunningDetails(entries.running, todos, { null }, now = now, plans = plans)

        assertEquals(0, overview.activeCount)
        assertEquals(1, overview.queuedCount)
        assertEquals(listOf("t-slot-queued"), overview.queuedItems.map { it.id })
        assertTrue(overview.queuedItems.single().queued)
        assertEquals(0, overview.externalCount)

        assertTrue(details.active.isEmpty())
        assertEquals(listOf("t-slot-queued"), details.queued.map { it.entry.todo.id })
    }

    @Test
    fun `end-to-end legacy agent external block is excluded from queued and 72h inactive child stays out of overview queued steps`() {
        val inactive72hIso = Instant.ofEpochMilli(now - 72 * 3_600_000L).toString()
        val externalBlockedAgent = Session(
            machineId = "box",
            sessionId = "ses_ext_blocked",
            title = "External wait worker",
            state = "idle",
            status = "done",
            work = WorkState(phase = "blocked", on = "external"),
            updatedAt = recent,
        )
        val legacyExternalTodo = Todo(
            id = "t-legacy-ext",
            title = "Wait on upstream release",
            origin = "main",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "ses_ext_blocked", title = "External wait worker")),
            createdAt = recent,
            updatedAt = recent,
        )

        val activeWorker = Session(
            machineId = "box",
            sessionId = "ses_parent_worker",
            title = "Active step worker",
            state = "working",
            status = "working",
            updatedAt = recent,
        )
        val parentConcern = Todo(
            id = "c-parent",
            title = "Quarterly migration",
            kind = "concern",
            origin = "main",
            createdAt = inactive72hIso,
            updatedAt = recent,
        )
        val activeChild = Todo(
            id = "t-child-active",
            title = "Migrate storage",
            partOf = "c-parent",
            origin = "main",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "ses_parent_worker", title = "Active step worker")),
            createdAt = recent,
            updatedAt = recent,
        )
        val shelved72hChild = Todo(
            id = "t-child-72h",
            title = "Stale follow-up step",
            partOf = "c-parent",
            origin = "main",
            createdAt = inactive72hIso,
            updatedAt = inactive72hIso,
        )

        val todos = listOf(legacyExternalTodo, parentConcern, activeChild, shelved72hChild)
        val sessions = listOf(externalBlockedAgent, activeWorker)
        val sessionMap = sessions.associateBy { it.key }
        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = todos,
            sessions = sessions,
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )

        // 72h child is in entries.shelved and NOT in entries.running
        assertEquals(listOf("t-child-72h"), entries.shelved.filterIsInstance<RunningEntry.Task>().map { it.todo.id })

        val overview = buildRunningOverview(entries.running, todos, { sessionMap[it] }, now = now)
        val details = partitionRunningDetails(entries.running, todos, { sessionMap[it] }, now = now)

        // Legacy agent work.phase == blocked on external is externalItems, NOT queued
        assertEquals(0, overview.queuedCount)
        assertEquals(listOf("t-legacy-ext"), overview.externalItems.map { it.id })
        assertTrue(details.queued.isEmpty())

        // Active parent overview group does NOT include the 72h shelved child as a queued step
        val parentItem = overview.activeItems.single { it.id == "c-parent" }
        assertFalse(parentItem.steps.any { it.todo.id == "t-child-72h" })
        assertEquals(listOf("t-child-active"), parentItem.steps.map { it.todo.id })
    }

    @Test
    fun `idle open concern without children or queue blockers stays out of queued in overview and details`() {
        val idleConcern = Todo(
            id = "c-idle-open",
            title = "Q4 reliability track",
            kind = "concern",
            origin = "main",
            createdAt = recent,
            updatedAt = recent,
        )

        val todos = listOf(idleConcern)
        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = todos,
            sessions = emptyList(),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )

        val overview = buildRunningOverview(entries.running, todos, { null }, now = now)
        val details = partitionRunningDetails(entries.running, todos, { null }, now = now)

        assertEquals(0, overview.queuedCount)
        assertTrue(overview.queuedItems.isEmpty())
        assertEquals(listOf("c-idle-open"), overview.activeItems.map { it.id })
        assertFalse(overview.activeItems.single().queued)
        assertTrue(details.queued.isEmpty())
        assertEquals(listOf("c-idle-open"), details.active.filterIsInstance<RunningEntry.Task>().map { it.todo.id })
    }

    @Test
    fun `explicit generic park stays external even when task also has an unmet prerequisite`() {
        val worker = Session(
            machineId = "box",
            sessionId = "ses_dep",
            title = "Prereq worker",
            state = "working",
            status = "working",
            updatedAt = recent,
        )
        val prereq = Todo(
            id = "t-dep-open",
            title = "Prepare backend API",
            origin = "main",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "ses_dep", title = "Prereq worker")),
            createdAt = recent,
            updatedAt = recent,
        )
        val explicitlyParked = Todo(
            id = "t-explicit-park",
            title = "Roll out partner integration",
            origin = "main",
            after = listOf("t-dep-open"),
            prerequisiteBlockers = listOf("t-dep-open"),
            supervision = Supervision(state = "parked"),
            wait = TodoWait(kind = TodoWaitKind.Parked, reason = "Paused until partner window opens"),
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Parked),
            createdAt = recent,
            updatedAt = recent,
        )

        val todos = listOf(prereq, explicitlyParked)
        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = todos,
            sessions = listOf(worker),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )

        val lookup = { key: SessionKey -> if (key == worker.key) worker else null }
        assertEquals(listOf("task:t-dep-open"), entries.running.map { it.key })
        assertEquals(listOf("task:t-explicit-park"), entries.parked.map { it.key })

        val overview = buildRunningOverview(entries.running, todos, lookup, now = now)
        val details = partitionRunningDetails(entries.running, todos, lookup, now = now)

        assertEquals(1, overview.activeCount)
        assertEquals(listOf("t-dep-open"), overview.activeItems.map { it.id })
        assertEquals(0, overview.queuedCount)
        assertTrue(overview.queuedItems.isEmpty())
        assertEquals(0, overview.externalCount)
        assertTrue(details.queued.isEmpty())

        // Direct buildRunningOverview call still classifies explicit generic park as passiveExternal, never queued
        val directOverview = buildRunningOverview(
            entries.running + entries.parked,
            todos,
            lookup,
            now = now,
        )
        assertEquals(0, directOverview.queuedCount)
        assertEquals(listOf("t-explicit-park"), directOverview.externalItems.map { it.id })
        assertTrue(directOverview.externalItems.single().passiveExternal)
        assertFalse(directOverview.externalItems.single().queued)
    }

    @Test
    fun `parent summary ignores in-tree sibling after dependencies and surfaces root child external wait reason`() {
        val parent = Todo(
            id = "c-multi-pr",
            title = "Ship multi-PR feature",
            kind = "concern",
            origin = "main",
            createdAt = earlier,
            updatedAt = recent,
        )
        val pr1 = Todo(
            id = "t-pr-1",
            title = "PR-1: Domain API",
            partOf = "c-multi-pr",
            origin = "main",
            supervision = Supervision(state = "parked"),
            wait = TodoWait(
                kind = TodoWaitKind.ExternalEvent,
                reason = "Waiting for upstream CI session_id=ses_abc12345\nSecond line details",
            ),
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Parked),
            createdAt = earlier,
            updatedAt = recent,
        )
        val pr2 = Todo(
            id = "t-pr-2",
            title = "PR-2: Android drawer",
            partOf = "c-multi-pr",
            origin = "main",
            after = listOf("t-pr-1"),
            prerequisiteBlockers = listOf("t-pr-1"),
            wait = TodoWait(
                kind = TodoWaitKind.TodoHandoff,
                handoffTodoId = TodoID("t-pr-1"),
                waitingOn = "PR-1: Domain API",
                reason = "Waiting on PR-1: Domain API",
            ),
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Parked),
            createdAt = recent,
            updatedAt = recent,
        )
        val pr3 = Todo(
            id = "t-pr-3",
            title = "PR-3: Verification",
            partOf = "c-multi-pr",
            origin = "main",
            after = listOf("t-pr-2"),
            createdAt = recent,
            updatedAt = recent,
        )

        val todos = listOf(parent, pr1, pr2, pr3)
        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = todos,
            sessions = emptyList(),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )

        val overview = buildRunningOverview(
            running = entries.running,
            allTodos = todos,
            lookup = { null },
            now = now,
            parked = entries.parked,
        )

        assertEquals(0, overview.activeCount)
        assertEquals(0, overview.queuedCount)
        assertEquals(1, overview.externalCount)

        val item = overview.externalItems.single()
        assertEquals("c-multi-pr", item.id)
        assertTrue(item.passiveExternal)
        assertFalse(item.queued)
        assertTrue(item.waitingOnTitles.isEmpty())
        assertEquals(OverviewSummary.ExternalWait("Waiting for upstream CI", pr1.wait), item.summary)

        val step1 = item.steps.first { it.todo.id == "t-pr-1" }
        assertTrue(step1.passiveExternal)
        assertFalse(step1.queued)
        assertEquals("Waiting for upstream CI", step1.externalWaitReason)

        val step2 = item.steps.first { it.todo.id == "t-pr-2" }
        assertTrue(step2.queued)
        assertFalse(step2.passiveExternal)
        assertEquals(listOf("PR-1: Domain API"), step2.waitingOnTitles)

        val step3 = item.steps.first { it.todo.id == "t-pr-3" }
        assertTrue(step3.queued)
        assertEquals(listOf("PR-2: Android drawer"), step3.waitingOnTitles)
    }

    @Test
    fun `parent summary ignores in-tree sibling after dependencies and surfaces root child external PR status`() {
        val parent = Todo(
            id = "c-pr-chain",
            title = "Land PR stack",
            kind = "concern",
            origin = "main",
            createdAt = earlier,
            updatedAt = recent,
        )
        val pr1 = Todo(
            id = "t-stack-1",
            title = "PR-1: Core parser",
            partOf = "c-pr-chain",
            origin = "main",
            prUrl = "https://github.com/org/repo/pull/101",
            prStatus = TodoPRStatus(
                url = "https://github.com/org/repo/pull/101",
                state = "open",
                review = "required",
                checkedAt = recent,
            ),
            createdAt = earlier,
            updatedAt = recent,
        )
        val pr2 = Todo(
            id = "t-stack-2",
            title = "PR-2: Follow-up cleanup",
            partOf = "c-pr-chain",
            origin = "main",
            after = listOf("t-stack-1"),
            createdAt = recent,
            updatedAt = recent,
        )

        val todos = listOf(parent, pr1, pr2)
        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = todos,
            sessions = emptyList(),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )
        val overview = buildRunningOverview(
            running = entries.running,
            allTodos = todos,
            lookup = { null },
            now = now,
            parked = entries.parked,
        )

        val item = overview.externalItems.single()
        assertTrue(item.waitingOnTitles.isEmpty())
        assertEquals(OverviewSummary.ExternalPr(TodoRestStatus.PrInReview), item.summary)
        val step2 = item.steps.first { it.todo.id == "t-stack-2" }
        assertTrue(step2.queued)
        assertEquals(listOf("PR-1: Core parser"), step2.waitingOnTitles)
    }

    @Test
    fun `parent summary preserves real out-of-tree after prerequisite while excluding in-tree sibling`() {
        val externalPrereq = Todo(
            id = "t-ext-dep",
            title = "Land shared contract",
            origin = "main",
            createdAt = earlier,
            updatedAt = recent,
        )
        val parent = Todo(
            id = "c-with-ext",
            title = "Build mobile drawer",
            kind = "concern",
            origin = "main",
            createdAt = earlier,
            updatedAt = recent,
        )
        val child1 = Todo(
            id = "t-c1",
            title = "PR-1: Wire view model",
            partOf = "c-with-ext",
            origin = "main",
            after = listOf("t-ext-dep"),
            wait = TodoWait(kind = TodoWaitKind.ExternalEvent, reason = "Waiting on external review"),
            createdAt = earlier,
            updatedAt = recent,
        )
        val child2 = Todo(
            id = "t-c2",
            title = "PR-2: Polish animation",
            partOf = "c-with-ext",
            origin = "main",
            after = listOf("t-c1"),
            createdAt = recent,
            updatedAt = recent,
        )

        val todos = listOf(externalPrereq, parent, child1, child2)
        val overview = buildRunningOverview(
            running = listOf(RunningEntry.Task(parent, TriageStatus.NotStarted), RunningEntry.Task(child2, TriageStatus.NotStarted)),
            allTodos = todos,
            lookup = { null },
            now = now,
        )

        val item = overview.externalItems.single { it.id == "c-with-ext" }
        assertEquals(listOf("Land shared contract"), item.waitingOnTitles)
        assertEquals(OverviewSummary.WaitingAfter(listOf("Land shared contract")), item.summary)
        val step2 = item.steps.first { it.todo.id == "t-c2" }
        assertEquals(listOf("PR-1: Wire view model"), step2.waitingOnTitles)
    }

    @Test
    fun `parent summary and step resolve parked review note, legacy external agent wait, and older over-48h parked child`() {
        val stale72h = Instant.ofEpochMilli(now - 72 * 3_600_000L).toString()
        val parentParkedNote = Todo(
            id = "c-parked-note",
            title = "Partner rollout",
            kind = "concern",
            origin = "main",
            createdAt = earlier,
            updatedAt = recent,
        )
        val parkedByReview = Todo(
            id = "t-parked-review",
            title = "Step 1: Partner sign-off",
            partOf = "c-parked-note",
            origin = "main",
            supervision = Supervision(
                state = "parked",
                reviews = listOf(
                    TaskReview(
                        at = recent,
                        verdict = "parked",
                        note = "Paused for partner window agy-1234abcd\nInternal line",
                    ),
                ),
            ),
            createdAt = stale72h,
            updatedAt = stale72h,
        )
        val queuedSibling = Todo(
            id = "t-parked-next",
            title = "Step 2: Flip rollout flag",
            partOf = "c-parked-note",
            origin = "main",
            after = listOf("t-parked-review"),
            createdAt = recent,
            updatedAt = recent,
        )
        val legacySession = Session(
            machineId = "box",
            sessionId = "ses_legacy_wait",
            title = "Legacy worker",
            state = "idle",
            status = "done",
            work = WorkState(phase = "blocked", on = "external", wait = "Waiting on DNS propagation machine_id=host-9"),
            updatedAt = recent,
        )
        val legacyParent = Todo(
            id = "c-legacy-ext",
            title = "DNS cutover",
            kind = "concern",
            origin = "main",
            createdAt = earlier,
            updatedAt = recent,
        )
        val legacyChild = Todo(
            id = "t-legacy-child",
            title = "Verify DNS record",
            partOf = "c-legacy-ext",
            origin = "main",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "ses_legacy_wait", title = "Legacy worker")),
            createdAt = recent,
            updatedAt = recent,
        )

        val todos = listOf(parentParkedNote, parkedByReview, queuedSibling, legacyParent, legacyChild)
        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = todos,
            sessions = listOf(legacySession),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )
        val overview = buildRunningOverview(
            running = entries.running,
            allTodos = todos,
            lookup = { if (it == legacySession.key) legacySession else null },
            now = now,
            parked = entries.parked,
        )

        val noteItem = overview.externalItems.first { it.id == "c-parked-note" }
        assertEquals(OverviewSummary.ExternalWait("Paused for partner window", null), noteItem.summary)
        val reviewStep = noteItem.steps.first { it.todo.id == "t-parked-review" }
        assertTrue(reviewStep.passiveExternal)
        assertEquals("Paused for partner window", reviewStep.externalWaitReason)

        val legacyItem = overview.externalItems.first { it.id == "c-legacy-ext" }
        assertEquals(OverviewSummary.ExternalWait("Waiting on DNS propagation", null), legacyItem.summary)
        val legacyStep = legacyItem.steps.first { it.todo.id == "t-legacy-child" }
        assertTrue(legacyStep.passiveExternal)
        assertEquals("Waiting on DNS propagation", legacyStep.externalWaitReason)
    }
}
