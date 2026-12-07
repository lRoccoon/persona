#if os(iOS) && canImport(PersonaNavigationSchedules)
import Foundation
import PersonaNavigationSchedules
import PersonaWire
import Testing
@testable import Persona

@MainActor @Suite(.serialized) struct SidebarNavigationSyncTests {
    private static let path = "/api/v1/navigation"

    @Test func readReorderVisibilitySaveAndSyncHubVisibility() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"""
            {"start":"home","pages":{"order":["home","routines","inbox","todos","p:demo/notes"],"shown":["routines"],"hidden":["todos"],"more":true,"groups":[{"id":"work","title":"Work"}],"assign":{"routines":"work"},"removed":["old"]}}
            """#)
        var savedBody: [String: Any]?
        hub.on("PUT", Self.path) { req in
            let body = try #require(req.body)
            savedBody = try #require(JSONSerialization.jsonObject(with: body) as? [String: Any])
            return body
        }

        let controller = SidebarNavigationController()
        var syncedHidden: Set<HubNavigationPage> = []
        controller.onConfirmedChange = { arrangement, _, _ in
            syncedHidden = SidebarNavigationCatalog.hiddenHubPages(in: arrangement)
        }
        let linkToken = NSObject()
        controller.bind(group: "", linkID: ObjectIdentifier(linkToken), api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        #expect(controller.snapshot.access == .editable)
        #expect(controller.canEdit)
        #expect(syncedHidden == [.todos])

        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: true,
            todosSplit: false,
            hasPersonalTodos: false,
            hasHealth: false,
            extensionPages: []
        )
        #expect(!catalog.contains { $0.id.rawValue == "settings" }, "Settings stays outside the editable catalog")
        let ordered = SidebarNavigationCatalog.orderedCatalog(catalog, using: controller.confirmedArrangement)
        #expect(ordered.map(\.id.rawValue).prefix(3).elementsEqual(["routines", "inbox", "todos"]))

        // Apply reorder + explicit visibility changes; local draft updates immediately.
        let newOrder = [
            SidebarNavigationCatalog.inbox,
            SidebarNavigationCatalog.routines,
            SidebarNavigationCatalog.todos,
            SidebarNavigationCatalog.knowledge,
            SidebarNavigationCatalog.machines,
        ]
        let reorderTask = controller.apply(.reorder(newOrder))
        let hideInboxTask = controller.apply(.setVisibility(SidebarNavigationCatalog.inbox, .hidden))
        let resetTodosTask = controller.apply(.setVisibility(SidebarNavigationCatalog.todos, .automatic))
        #expect(controller.snapshot.hasDraft)
        #expect(controller.snapshot.arrangement.visibility(of: SidebarNavigationCatalog.inbox) == .hidden)
        #expect(controller.snapshot.arrangement.visibility(of: SidebarNavigationCatalog.todos) == .automatic)
        await reorderTask?.value
        await hideInboxTask?.value
        await resetTodosTask?.value

        await controller.save()?.value
        #expect(!controller.snapshot.hasDraft)
        #expect(controller.snapshot.saveFailure == nil)
        #expect(syncedHidden == [.inbox])

        let sent = try #require(savedBody)
        #expect(Set(sent.keys) == ["pages"], "PUT carries only the pages field")
        let pages = try #require(sent["pages"] as? [String: Any])
        #expect((pages["order"] as? [String])?.first == "home", "Unavailable IDs retain their saved slots")
        #expect((pages["order"] as? [String])?.contains("p:demo/notes") == true)
        #expect(pages["hidden"] as? [String] == ["inbox"])
        #expect(pages["more"] as? Bool == true)
        #expect(pages["removed"] as? [String] == ["old"])
    }

    @Test func discardDraftRevertsUncommittedEdits() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"pages":{"order":["inbox","todos"],"shown":[],"hidden":[]}}"#)

        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        await controller.apply(.setVisibility(SidebarNavigationCatalog.inbox, .hidden))?.value
        #expect(controller.snapshot.hasDraft)
        #expect(controller.snapshot.arrangement.visibility(of: SidebarNavigationCatalog.inbox) == .hidden)

        await controller.discardDraft()?.value
        #expect(!controller.snapshot.hasDraft)
        #expect(controller.snapshot.arrangement == controller.snapshot.confirmedArrangement)
        #expect(controller.snapshot.arrangement.visibility(of: SidebarNavigationCatalog.inbox) == .automatic)
        #expect(hub.sent("PUT", Self.path).isEmpty)
    }

    @Test(arguments: [404, 405]) func oldHubFallbackOnReadAndWrite(status: Int) async {
        let readHub = FakeHub()
        readHub.on("GET", Self.path) { _ in throw APIError(status: status, message: "Not Found") }
        let readController = SidebarNavigationController()
        readController.bind(group: "", linkID: nil, api: readHub.client, hasFullAccess: true)
        await readController.refresh()?.value
        #expect(readController.snapshot.access == .unavailable)
        #expect(!readController.canEdit)
        #expect(readController.snapshot.refreshFailure == nil)

        // GET succeeds, PUT returns 404/405 -> readOnly, keeping readable choices and unsaved draft.
        let writeHub = FakeHub()
        writeHub.on("GET", Self.path, json: #"{"pages":{"order":["routines","inbox"],"shown":[],"hidden":[]}}"#)
        writeHub.on("PUT", Self.path) { _ in throw APIError(status: status, message: "Not Allowed") }
        let writeController = SidebarNavigationController()
        writeController.bind(group: "", linkID: nil, api: writeHub.client, hasFullAccess: true)
        await writeController.refresh()?.value
        await writeController.apply(.setVisibility(SidebarNavigationCatalog.inbox, .hidden))?.value
        await writeController.save()?.value
        #expect(writeController.snapshot.access == .readOnly)
        #expect(!writeController.canEdit)
        #expect(writeController.snapshot.hasDraft)
        #expect(writeController.snapshot.confirmedArrangement.order.map(\.rawValue) == ["routines", "inbox"])
    }

    @Test func restrictedAccessRoleBlocksEditingEvenWhenHubIsEditable() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"pages":{"order":["inbox","todos"],"shown":[],"hidden":[]}}"#)

        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: false)
        await controller.refresh()?.value
        #expect(controller.snapshot.access == .editable)
        #expect(!controller.canEdit)
        #expect(controller.apply(.setVisibility(SidebarNavigationCatalog.inbox, .hidden)) == nil)
        #expect(!controller.snapshot.hasDraft)
    }

    @Test func webSocketNavigationEventsRefreshOnlyMatchingLinkAndPagesPayload() async throws {
        let hub = FakeHub()
        var version = 1
        hub.on("GET", Self.path) { _ in
            if version == 1 {
                return Data(#"{"pages":{"order":["inbox","todos"],"shown":[],"hidden":[]}}"#.utf8)
            }
            return Data(#"{"pages":{"order":["todos","inbox"],"shown":[],"hidden":["routines"]}}"#.utf8)
        }

        let controller = SidebarNavigationController()
        let activeLink = NSObject()
        let otherLink = NSObject()
        controller.bind(group: "primary", linkID: ObjectIdentifier(activeLink), api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value
        #expect(hub.sent("GET", Self.path).count == 1)

        // Start/overview-only event leaves sidebar untouched.
        let startOnly = Data(#"{"type":"navigation","start":"inbox","overview":[]}"#.utf8)
        guard case .navigation(let decodedStart)? = ServerEvent.decode(startOnly) else {
            Issue.record("Expected ServerEvent.navigation")
            return
        }
        version = 2
        await controller.receiveWebSocketFrame(decodedStart, group: "primary", linkID: ObjectIdentifier(activeLink))?.value
        #expect(hub.sent("GET", Self.path).count == 1)

        // Pages event from a different link or group is ignored.
        let pagesFrame = Data(#"{"type":"navigation","pages":{"order":["todos","inbox"],"hidden":["routines"]}}"#.utf8)
        #expect(controller.receiveWebSocketFrame(pagesFrame, group: "secondary", linkID: ObjectIdentifier(activeLink)) == nil)
        #expect(controller.receiveWebSocketFrame(pagesFrame, group: "primary", linkID: ObjectIdentifier(otherLink)) == nil)
        #expect(hub.sent("GET", Self.path).count == 1)

        // Matching link + pages payload triggers fresh GET and updates confirmed arrangement.
        await controller.receiveWebSocketFrame(pagesFrame, group: "primary", linkID: ObjectIdentifier(activeLink))?.value
        #expect(hub.sent("GET", Self.path).count == 2)
        #expect(controller.confirmedArrangement.order.map(\.rawValue) == ["todos", "inbox"])
        #expect(controller.confirmedArrangement.visibility(of: SidebarNavigationCatalog.routines) == .hidden)
    }

    @Test func rebindingDropsStaleAsyncResponsesFromPreviousHub() async {
        let first = FakeHub(), second = FakeHub()
        let gate = AsyncGate()
        first.onAsync("GET", Self.path) { _ in await gate.wait() }
        second.on("GET", Self.path, json: #"{"pages":{"order":["kb","inbox"],"shown":[],"hidden":["inbox"]}}"#)

        let controller = SidebarNavigationController()
        let firstLink = NSObject(), secondLink = NSObject()
        controller.bind(group: "first", linkID: ObjectIdentifier(firstLink), api: first.client, hasFullAccess: true)
        let staleRefresh = controller.refresh()
        await gate.arrived()

        // Switch hub before first read completes.
        controller.bind(group: "second", linkID: ObjectIdentifier(secondLink), api: second.client, hasFullAccess: true)
        await controller.refresh()?.value
        #expect(controller.confirmedArrangement.visibility(of: SidebarNavigationCatalog.inbox) == .hidden)

        // Old hub responds late; it must not overwrite the new hub's snapshot.
        gate.resume(Data(#"{"pages":{"order":["todos"],"shown":["inbox"],"hidden":[]}}"#.utf8))
        await staleRefresh?.value
        #expect(controller.confirmedArrangement.order.map(\.rawValue) == ["kb", "inbox"])
        #expect(controller.confirmedArrangement.visibility(of: SidebarNavigationCatalog.inbox) == .hidden)
    }

    @Test func explicitHiddenWinsOverShownAndDefaults() {
        let arrangement = NavigationArrangement(
            order: [SidebarNavigationCatalog.routines, SidebarNavigationCatalog.inbox, SidebarNavigationCatalog.todos],
            shown: [SidebarNavigationCatalog.inbox],
            hidden: [SidebarNavigationCatalog.inbox]
        )
        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: true,
            todosSplit: false,
            hasPersonalTodos: false,
            hasHealth: false,
            extensionPages: []
        )
        let visible = SidebarNavigationCatalog.visiblePages(catalog, using: arrangement)
        #expect(!visible.contains { $0.id == SidebarNavigationCatalog.inbox })
        #expect(visible.first?.id == SidebarNavigationCatalog.routines)
        #expect(visible.map(\.id).prefix(2) == [SidebarNavigationCatalog.routines, SidebarNavigationCatalog.todos])
    }

    @Test func savedVisibilityCannotShowAnUnloadedPersonalToDosPage() {
        let personal = SidebarNavigationCatalog.personalTodos
        let arrangement = NavigationArrangement(order: [personal], shown: [personal])
        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: true,
            todosSplit: true,
            hasPersonalTodos: false,
            hasHealth: false,
            extensionPages: []
        )
        let visible = SidebarNavigationCatalog.visiblePages(catalog, using: arrangement).map(\.id)
        #expect(visible.contains(SidebarNavigationCatalog.tasks))
        #expect(!visible.contains(personal))
    }

    private final class AsyncGate {
        private var continuation: CheckedContinuation<Data, Never>?
        private var arrival: CheckedContinuation<Void, Never>?

        func wait() async -> Data {
            await withCheckedContinuation { cont in
                continuation = cont
                arrival?.resume()
                arrival = nil
            }
        }

        func arrived() async {
            if continuation == nil {
                await withCheckedContinuation { arrival = $0 }
            }
        }

        func resume(_ data: Data) {
            continuation?.resume(returning: data)
            continuation = nil
        }
    }
}
#endif
