import Foundation
import Testing
@testable import Persona

/// Unit tests for `TaskNavigationRouter` and its thin forwarding bridge on `TasksStore`.
@MainActor
struct TaskNavigationRouterTests {
    @Test func openTaskAndAgentUpdateHasPendingDetailAndClearDetailResetsBoth() {
        let router = TaskNavigationRouter()
        #expect(!router.hasPendingDetail)

        router.openTask("todo-1")
        #expect(router.detailTask == "todo-1")
        #expect(router.detailTaskAgent == nil)
        #expect(router.hasPendingDetail)

        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s1")
        router.openAgent(agent)
        #expect(router.detailAgent == agent)
        #expect(router.hasPendingDetail)

        router.clearDetail()
        #expect(router.detailTask == nil)
        #expect(router.detailTaskAgent == nil)
        #expect(router.detailAgent == nil)
        #expect(!router.hasPendingDetail)
    }

    @Test func clearTaskIfShowingOnlyClearsMatchingTaskID() {
        let router = TaskNavigationRouter()
        router.openTask("todo-keep")
        router.clearTaskIfShowing("todo-other")
        #expect(router.detailTask == "todo-keep")

        router.clearTaskIfShowing("todo-keep")
        #expect(router.detailTask == nil)
    }

    @Test func deferAfterBoardIsMutuallyExclusiveAndPromotesOnDismissal() {
        let router = TaskNavigationRouter()
        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s2")

        router.openBoard()
        #expect(router.showBoard)

        router.deferTaskAfterBoard("todo-board")
        #expect(!router.showBoard)
        #expect(router.openAfterBoard == "todo-board")
        #expect(router.openAgentAfterBoard == nil)

        router.deferAgentAfterBoard(agent)
        #expect(!router.showBoard)
        #expect(router.openAfterBoard == nil)
        #expect(router.openAgentAfterBoard == agent)

        router.promoteAfterBoardDismissal()
        #expect(router.openAfterBoard == nil)
        #expect(router.openAgentAfterBoard == nil)
        #expect(router.detailTask == nil)
        #expect(router.detailAgent == agent)
    }

    @Test func deferTaskAfterBoardPromotesTaskDetailOnDismissal() {
        let router = TaskNavigationRouter()
        router.openBoard()
        router.deferTaskAfterBoard("todo-after-board")
        router.promoteAfterBoardDismissal()
        #expect(router.openAfterBoard == nil)
        #expect(router.detailTask == "todo-after-board")
        #expect(router.detailTaskAgent == nil)
    }

    @Test func trayRequestConsumesOnlyMatchingConversationAtomically() {
        let router = TaskNavigationRouter()
        router.requestTray(.running, conversation: "conv-a")

        #expect(router.takeTrayRequest(for: "conv-b") == nil)
        #expect(router.trayRequest?.conversation == "conv-a")
        #expect(router.trayRequest?.tray == .running)

        #expect(router.takeTrayRequest(for: "conv-a") == .running)
        #expect(router.trayRequest == nil)
        #expect(router.takeTrayRequest(for: "conv-a") == nil)
    }

    @Test func expandAndTakeFullAgentConsumeOneShotRouteAtomically() {
        let router = TaskNavigationRouter()
        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s3")
        router.openDispatchedTask("todo-dispatch", agent: agent, pushAgent: false)
        #expect(router.detailTask == "todo-dispatch")
        #expect(router.detailTaskAgent == agent)

        router.expand(agent)
        #expect(router.detailTask == nil)
        #expect(router.detailTaskAgent == nil)
        #expect(router.detailAgent == nil)
        #expect(router.fullAgent == agent)

        #expect(router.takeFullAgent() == agent)
        #expect(router.fullAgent == nil)
        #expect(router.takeFullAgent() == nil)
    }

    @Test func openDispatchedTaskAndTakeDetailPreserveSemantics() {
        let router = TaskNavigationRouter()
        let key = SessionKey(group: "hub", machineID: "m1", sessionID: "s4")

        router.openDispatchedTask("todo-d", agent: key, pushAgent: false)
        #expect(router.takeDetail() == TaskDetailRoute(todo: "todo-d", taskAgent: key))
        #expect(!router.hasPendingDetail)
        #expect(router.takeDetail() == nil)

        router.openDispatchedTask("todo-d2", agent: key, pushAgent: true)
        #expect(router.fullAgent == key)
        #expect(!router.hasPendingDetail)

        router.openDispatchedTask("todo-no-agent", agent: nil, pushAgent: true)
        #expect(router.fullAgent == nil)
        #expect(router.detailTask == "todo-no-agent")
        #expect(router.detailTaskAgent == nil)
    }

    @Test func resetClearsEveryNavigationSlotIncludingTrayRequest() {
        let router = TaskNavigationRouter()
        let key = SessionKey(group: "hub", machineID: "m1", sessionID: "s5")
        router.openDispatchedTask("todo-r", agent: key, pushAgent: false)
        router.openAgent(key)
        router.fullAgent = key
        router.showBoard = true
        router.openAfterBoard = "todo-b"
        router.openAgentAfterBoard = key
        router.requestTray(.summary, conversation: "conv-1")

        router.reset()

        #expect(router.detailTask == nil)
        #expect(router.detailTaskAgent == nil)
        #expect(router.detailAgent == nil)
        #expect(router.fullAgent == nil)
        #expect(!router.showBoard)
        #expect(router.openAfterBoard == nil)
        #expect(router.openAgentAfterBoard == nil)
        #expect(router.trayRequest == nil)
        #expect(!router.hasPendingDetail)
    }

    @Test func tasksStoreThinForwardingBridgeDelegatesToInjectedRouterAndIsolatesInstances() {
        let sharedRouter = TaskNavigationRouter()
        let store = TasksStore(
            todoStore: TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}),
            navigation: sharedRouter
        )
        let other = TasksStore(
            todoStore: TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        )

        let key = SessionKey(group: "hub", machineID: "m1", sessionID: "s6")
        store.detailTask = "todo-compat"
        #expect(sharedRouter.detailTask == "todo-compat")
        #expect(other.detailTask == nil)

        sharedRouter.requestTray(.running, conversation: "conv-x")
        #expect(store.trayRequest == sharedRouter.trayRequest)
        #expect(store.trayRequest?.conversation == "conv-x")
        #expect(store.trayRequest?.tray == .running)
        #expect(other.trayRequest == nil)

        store.openDispatchedTask("todo-d", agent: key, pushAgent: false)
        #expect(sharedRouter.detailTask == "todo-d")
        #expect(sharedRouter.detailTaskAgent == key)

        store.forget()
        #expect(sharedRouter.detailTask == nil)
        #expect(sharedRouter.detailTaskAgent == nil)
        #expect(sharedRouter.trayRequest == nil)
        #expect(!sharedRouter.showBoard)
    }
}
