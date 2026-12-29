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

    @Test func omissionsAndEnabledOptInControlSidebarAndMoreWithoutChangingAccess() async throws {
        let hub = FakeHub()
        let layout = #"""
            {"shown":["inbox"],"hidden":["routines","kb"],"groups":[{"id":"work"}],"assign":{"inbox":"work"}}
            """#
        hub.on("GET", Self.path, json: #"""
            {"pages":\#(layout),"sidebar_omitted":["settings","inbox","routines","machines","home","messages","published","persona"],"sidebar_enabled":["todos","kb","inbox","settings"]}
            """#)
        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client)
        let event = Data(#"{"type":"navigation","sidebar_omitted":["inbox"]}"#.utf8)
        guard case .navigation(let frame)? = ServerEvent.decode(event) else {
            Issue.record("Expected a sidebar-only navigation event")
            return
        }
        await controller.receiveWebSocketFrame(frame, group: "", linkID: nil)?.value
        let omitted = controller.snapshot.sidebarOmitted
        let enabled = controller.snapshot.sidebarEnabled
        let arrangement = controller.confirmedArrangement
        // Settings is now an ordinary omittable/opt-in key under navigation_sidebar_visibility_v2.
        #expect(omitted.contains(NavigationPageID(rawValue: "settings")))
        #expect(enabled.contains(NavigationPageID(rawValue: "settings")))
        #expect(SidebarNavigationCatalog.hiddenHubPages(in: arrangement) == [.routines])
        #expect(arrangement.assign?["inbox"] == "work")
        #expect(arrangement.visibility(of: SidebarNavigationCatalog.inbox) == .shown)
        let pages = SidebarNavigationCatalog.availablePages(
            hasMessages: true, hasStarred: false, hasTodos: true, todosSplit: false,
            hasPersonalTodos: false, hasHealth: false, extensionPages: []
        )
        // Fresh/empty sidebar_enabled hides all built-in pages (never inferred from pages.shown).
        #expect(SidebarNavigationCatalog.visiblePages(pages, using: arrangement, sidebarOmitted: [], sidebarEnabled: []).isEmpty)
        let visible = SidebarNavigationCatalog.visiblePages(pages, using: arrangement, sidebarOmitted: omitted, sidebarEnabled: enabled)
        #expect(visible.map(\.id) == [SidebarNavigationCatalog.todos])
        #expect(SidebarNavigationCatalog.resolve(SidebarNavigationCatalog.inbox, in: pages) != nil)

        func card(_ id: String) -> MorePage.Card {
            .init(id: id, title: id, symbol: Theme.Icon.inbox, color: Theme.Hue.orange, target: .route(.inbox))
        }
        let main = ["home", "inbox", "messages", "published-pages", "todos", "p:notes/index"].map(card)
        #expect(!SidebarNavigationCatalog.showsEntry("assistant", omitting: omitted, enabling: enabled))
        // Settings is omitted here, so the sidebar Settings row is hidden (footer/top-bar recovery stays reachable).
        #expect(!SidebarNavigationCatalog.showsEntry("settings", omitting: omitted, enabling: enabled))
        #expect(!SidebarNavigationCatalog.showsEntry("settings", omitting: [], enabling: []))
        #expect(SidebarNavigationCatalog.showsEntry("settings", omitting: [], enabling: [SidebarNavigationCatalog.settings]))
        // Extension pages (`p:*`) are default-hidden under v2 until explicitly listed in sidebar_enabled.
        let more = MorePage.visibleCards(main: main, away: ["routines", "kb"].map(card), omitting: omitted, enabling: enabled)
        #expect(more.main.map(\.id) == ["todos"])
        #expect(more.away.map(\.id) == ["kb"])
        let moreWithExt = MorePage.visibleCards(
            main: main, away: ["routines", "kb"].map(card),
            omitting: omitted, enabling: enabled.union([NavigationPageID(rawValue: "p:notes/index")])
        )
        #expect(moreWithExt.main.map(\.id) == ["todos", "p:notes/index"])
        let moreWithOmittedExt = MorePage.visibleCards(
            main: main, away: ["routines", "kb"].map(card),
            omitting: omitted.union([NavigationPageID(rawValue: "p:notes/index")]),
            enabling: enabled.union([NavigationPageID(rawValue: "p:notes/index")])
        )
        #expect(moreWithOmittedExt.main.map(\.id) == ["todos"])

        // Restoring a row alone must not publish a change to legacy page visibility.
        controller.onConfirmedChange = { _, _, _ in Issue.record("Unexpected change to page access") }
        hub.on("GET", Self.path, json: #"{"pages":\#(layout),"sidebar_omitted":[],"sidebar_enabled":["todos","kb","settings"]}"#)
        await controller.receiveWebSocketFrame(frame, group: "", linkID: nil)?.value
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(controller.snapshot.sidebarEnabled == [SidebarNavigationCatalog.todos, SidebarNavigationCatalog.knowledge, SidebarNavigationCatalog.settings])
        #expect(controller.confirmedArrangement == arrangement)
    }

    @Test func sidebarEntryWritesSupportV1AndV2IncludingSettingsAndReset() async throws {
        let hub = FakeHub()
        let v1: Set<String> = ["navigation_sidebar_visibility_v1"]
        let v2: Set<String> = ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"]
        hub.on("GET", Self.path, json: #"{"pages":{"hidden":["todos"]},"sidebar_omitted":["inbox"],"sidebar_enabled":[]}"#)
        hub.on("PATCH", Self.path) { req in
            let fields = try JSONDecoder().decode([String: String].self, from: try #require(req.body))
            switch fields["op"] {
            case "enable_page":
                return Data("{\"sidebar_enabled\":[\"\(fields["page"] ?? "")\"]}".utf8)
            case "disable_page":
                return Data(#"{"sidebar_enabled":[]}"#.utf8)
            case "restore_page":
                return Data(#"{"sidebar_omitted":[]}"#.utf8)
            default:
                return Data(#"{"sidebar_omitted":["settings"]}"#.utf8)
            }
        }
        hub.on("PUT", Self.path, json: #"{"sidebar_enabled":[],"sidebar_omitted":[]}"#)

        let controller = SidebarNavigationController()
        let inbox = SidebarNavigationCatalog.inbox
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: false)
        await controller.refresh()?.value
        #expect(controller.updateSidebar(.restore, page: inbox, features: v1) == nil)
        #expect(controller.updateSidebar(.enable, page: inbox, features: v2) == nil)

        controller.bind(group: "", linkID: nil, api: hub.client)
        await controller.refresh()?.value
        #expect(controller.updateSidebar(.restore, page: inbox, features: []) == nil)
        #expect(controller.updateSidebar(.enable, page: inbox, features: v1) == nil)
        #expect(hub.sent("PATCH", Self.path).isEmpty)

        // Enabling an omitted built-in page sends enable_page + restore_page.
        let enableInbox = controller.setPageVisible(inbox, visible: true, features: v2)
        #expect(controller.updatingEntry == inbox)
        #expect(controller.updateSidebar(.restore, page: inbox, features: v2) == nil)
        await enableInbox?.value
        let patches = hub.sent("PATCH", Self.path)
        #expect(patches.count == 2)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[0].body)) == ["op": "enable_page", "page": "inbox"])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[1].body)) == ["op": "restore_page", "page": "inbox"])
        #expect(controller.snapshot.sidebarEnabled == [inbox])
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(controller.confirmedArrangement.hidden == [SidebarNavigationCatalog.todos])
        #expect(hub.sent("PUT", Self.path).isEmpty)

        // Settings can be enabled and disabled just like any other built-in page.
        await controller.setPageVisible(SidebarNavigationCatalog.settings, visible: true, features: v2)?.value
        #expect(controller.snapshot.sidebarEnabled == [SidebarNavigationCatalog.settings])

        // Reset to defaults PUTs {"sidebar_enabled": [], "sidebar_omitted": []} without touching pages.
        await controller.resetSidebarVisibility(features: v2)?.value
        let resetReq = try #require(hub.sent("PUT", Self.path).last)
        let resetBody = try #require(resetReq.body)
        let resetObj = try #require(JSONSerialization.jsonObject(with: resetBody) as? [String: Any])
        #expect(Set(resetObj.keys) == ["sidebar_enabled", "sidebar_omitted"])
        #expect(resetObj["sidebar_enabled"] as? [String] == [])
        #expect(resetObj["sidebar_omitted"] as? [String] == [])
        #expect(controller.snapshot.sidebarEnabled.isEmpty)
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(controller.confirmedArrangement.hidden == [SidebarNavigationCatalog.todos])
    }

    @Test func extensionPagesFollowV2EnableDisableAndPreserveV1Compatibility() async throws {
        let v1: Set<String> = [NavigationSidebarVisibility.v1Feature]
        let v2: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let extPage = NavigationPageID(rawValue: "p:markets/watchlist")

        // 1. v2 hub: enabling an omitted extension page sends enable_page + restore_page; hiding sends disable_page.
        let v2State = HealthHubState(omitted: [extPage.rawValue], enabled: [])
        let v2Hub = FakeHub()
        v2State.install(on: v2Hub)
        let v2Controller = SidebarNavigationController()
        v2Controller.bind(group: "ext-v2-\(UUID().uuidString)", linkID: nil, api: v2Hub.client, hasFullAccess: true)
        v2Controller.noteHubFeatures(v2, authoritative: true)
        await v2Controller.refresh()?.value

        await v2Controller.setPageVisible(extPage, visible: true, features: v2)?.value
        var patches = v2Hub.sent("PATCH", Self.path)
        #expect(patches.count == 2)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[0].body))
            == ["op": "enable_page", "page": extPage.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[1].body))
            == ["op": "restore_page", "page": extPage.rawValue])
        #expect(v2Controller.snapshot.sidebarEnabled == [extPage])
        #expect(v2Controller.snapshot.sidebarOmitted.isEmpty)

        await v2Controller.setPageVisible(extPage, visible: false, features: v2)?.value
        patches = v2Hub.sent("PATCH", Self.path)
        #expect(patches.count == 4)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[2].body))
            == ["op": "disable_page", "page": extPage.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[3].body))
            == ["op": "omit_page", "page": extPage.rawValue])
        #expect(v2Controller.snapshot.sidebarEnabled.isEmpty)
        #expect(v2Controller.snapshot.sidebarOmitted == [extPage])

        // 2. v1-only hub: enabling an omitted extension page sends restore_page + local opt-in;
        //    hiding sends omit_page + clears local opt-in; failed PATCH rolls back local state cleanly.
        let groupV1 = "ext-v1-\(UUID().uuidString)"
        defer {
            StateCache.remove(SidebarNavigationController.syncedCacheKey(group: groupV1))
            StateCache.remove(SidebarNavigationController.localEnabledCacheKey(group: groupV1))
        }
        let v1State = HealthHubState(omitted: [extPage.rawValue], enabled: [])
        let v1Hub = FakeHub()
        v1State.install(on: v1Hub)
        var failNextPatch = true
        v1Hub.on("PATCH", Self.path) { req in
            if failNextPatch {
                failNextPatch = false
                throw APIError(status: 503, message: "Unavailable")
            }
            return try v1State.patch(req)
        }
        let v1Controller = SidebarNavigationController()
        v1Controller.bind(group: groupV1, linkID: nil, api: v1Hub.client, hasFullAccess: true)
        v1Controller.noteHubFeatures(v1, authoritative: true)
        await v1Controller.refresh()?.value

        // Failed restore_page does not mutate localEnabledPages.
        await v1Controller.setPageVisible(extPage, visible: true, features: v1)?.value
        #expect(v1Controller.sidebarFailure == .httpStatus(503))
        #expect(!v1Controller.localEnabledPages.contains(extPage))
        #expect(v1Controller.snapshot.sidebarOmitted == [extPage])

        // Retry succeeds: restores omission and opts in locally.
        await v1Controller.setPageVisible(extPage, visible: true, features: v1)?.value
        #expect(v1Controller.sidebarFailure == nil)
        #expect(v1Controller.localEnabledPages.contains(extPage))
        #expect(v1Controller.snapshot.sidebarOmitted.isEmpty)

        // Failed omit_page preserves localEnabledPages.
        failNextPatch = true
        await v1Controller.setPageVisible(extPage, visible: false, features: v1)?.value
        #expect(v1Controller.sidebarFailure == .httpStatus(503))
        #expect(v1Controller.localEnabledPages.contains(extPage))

        // Retry hide succeeds: omits on hub and clears localEnabledPages.
        await v1Controller.setPageVisible(extPage, visible: false, features: v1)?.value
        #expect(v1Controller.sidebarFailure == nil)
        #expect(!v1Controller.localEnabledPages.contains(extPage))
        #expect(v1Controller.snapshot.sidebarOmitted == [extPage])
    }

    @Test func sidebarEntryFailureAndStaleRetryCannotChangeAnotherHub() async {
        let hub = FakeHub(), next = FakeHub()
        let features: Set<String> = ["navigation_sidebar_visibility_v1"]
        hub.on("GET", Self.path, json: #"{"sidebar_omitted":["inbox"]}"#)
        hub.on("PATCH", Self.path) { _ in throw APIError(status: 503, message: "Unavailable") }
        let controller = SidebarNavigationController()
        controller.bind(group: "first", linkID: nil, api: hub.client)
        await controller.refresh()?.value
        let inbox = SidebarNavigationCatalog.inbox
        await controller.updateSidebar(.restore, page: inbox, features: features)?.value
        #expect(controller.sidebarFailure == .httpStatus(503))
        #expect(controller.snapshot.sidebarOmitted == [inbox])
        let gate = AsyncGate()
        hub.onAsync("PATCH", Self.path) { _ in await gate.wait() }
        let retry = controller.updateSidebar(.restore, page: inbox, features: features)
        await gate.arrived()
        next.on("GET", Self.path, json: #"{"sidebar_omitted":["routines"]}"#)
        controller.bind(group: "second", linkID: nil, api: next.client)
        await controller.refresh()?.value
        gate.resume(Data(#"{"sidebar_omitted":[]}"#.utf8))
        await retry?.value
        #expect(controller.sidebarFailure == nil)
        #expect(controller.updatingEntry == nil)
        #expect(controller.snapshot.sidebarOmitted == [SidebarNavigationCatalog.routines])
    }

    @Test func sidebarEditorSeparatesHiddenShortcutsFromPageAccessAndOrder() throws {
        let watchlist = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"watchlist","title":"Watchlist","placement":"nav_page","extension":"markets"}"#.utf8)
        )
        let pages = SidebarNavigationCatalog.availablePages(hasMessages: false, hasStarred: false, hasTodos: true,
                                                           todosSplit: false, hasPersonalTodos: false, hasHealth: false,
                                                           extensionPages: [watchlist])
        let inbox = SidebarNavigationCatalog.inbox
        let todos = SidebarNavigationCatalog.todos
        let home = NavigationPageID(rawValue: "home")
        let settings = SidebarNavigationCatalog.settings
        let watchlistID = NavigationPageID(rawValue: "p:markets/watchlist")
        let arrangement = NavigationArrangement(order: [inbox, todos], hidden: [todos])

        // Default (empty sidebar_enabled): all built-in pages (including settings) and extension pages live in `hidden`.
        let freshEditor = SidebarNavigationCatalog.EditorPages(pages, arrangement: arrangement, omitted: [], enabled: [])
        #expect(freshEditor.pages.isEmpty)
        #expect(freshEditor.hidden.contains { $0.id == inbox })
        #expect(freshEditor.hidden.contains { $0.id == todos })
        #expect(freshEditor.hidden.contains { $0.id == home })
        #expect(freshEditor.hidden.contains { $0.id == settings })
        #expect(freshEditor.hidden.contains { $0.id == watchlistID })

        // Explicitly enabled pages move into `pages`, unless also listed in `omitted`.
        // Fixed destinations (e.g. settings, home) do not expose arrangement controls (`supportsArrangement == false`).
        let editor = SidebarNavigationCatalog.EditorPages(
            pages,
            arrangement: arrangement,
            omitted: [inbox, home],
            enabled: [inbox, todos, home, settings, watchlistID]
        )
        #expect(editor.pages.map(\.id) == [todos, watchlistID, settings])
        #expect(editor.pages.first(where: { $0.id == todos })?.supportsArrangement == true)
        #expect(editor.pages.first(where: { $0.id == watchlistID })?.supportsArrangement == true)
        #expect(editor.pages.first(where: { $0.id == settings })?.supportsArrangement == false)
        #expect(editor.hidden.first(where: { $0.id == home })?.supportsArrangement == false)
        #expect(editor.hidden.contains { $0.id == inbox })
        #expect(editor.hidden.contains { $0.id == home })
        #expect(!editor.pages.contains { $0.id == inbox })
    }

    @Test func demoModeAllowsLocalSidebarVisibilityTogglingAndReset() {
        let controller = SidebarNavigationController()
        let demoAPI = APIClient(config: .demo)
        controller.bind(group: "demo", linkID: nil, api: demoAPI, hasFullAccess: false)
        #expect(controller.isDemoMode)
        #expect(!controller.isBound)
        #expect(controller.canToggleLocalSidebarVisibility(features: []))
        #expect(controller.effectiveSidebarEnabled(features: []).isEmpty)

        let extPage = NavigationPageID(rawValue: "p:markets/watchlist")
        _ = controller.setPageVisible(SidebarNavigationCatalog.inbox, visible: true, features: [])
        _ = controller.setPageVisible(SidebarNavigationCatalog.settings, visible: true, features: [])
        _ = controller.setPageVisible(extPage, visible: true, features: [])
        #expect(controller.effectiveSidebarEnabled(features: []) == [SidebarNavigationCatalog.inbox, SidebarNavigationCatalog.settings, extPage])

        _ = controller.setPageVisible(SidebarNavigationCatalog.inbox, visible: false, features: [])
        _ = controller.setPageVisible(extPage, visible: false, features: [])
        #expect(controller.effectiveSidebarEnabled(features: []) == [SidebarNavigationCatalog.settings])

        _ = controller.resetSidebarVisibility(features: [])
        #expect(controller.effectiveSidebarEnabled(features: []).isEmpty)
    }

    @Test func coldOfflineStartupRestoresCachedSyncedEnabledPagesBeforeHello() async throws {
        let group = "cached-v2-\(UUID().uuidString)"
        let syncedKey = SidebarNavigationController.syncedCacheKey(group: group)
        let localKey = SidebarNavigationController.localEnabledCacheKey(group: group)
        defer {
            StateCache.remove(syncedKey)
            StateCache.remove(localKey)
        }

        // 1. First session negotiates v2 and syncs sidebar_enabled = [inbox, kb].
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"pages":{"order":[],"shown":[],"hidden":[]},"sidebar_enabled":["inbox","kb"],"sidebar_omitted":[]}"#)
        let writer = SidebarNavigationController()
        writer.bind(group: group, linkID: nil, api: hub.client)
        writer.noteHubFeatures([NavigationSidebarVisibility.v2Feature], authoritative: true)
        await writer.refresh()?.value
        await CacheWrites.drain()
        #expect(writer.effectiveSidebarEnabled(features: [NavigationSidebarVisibility.v2Feature]) == [SidebarNavigationCatalog.inbox, SidebarNavigationCatalog.knowledge])

        // 2. Cold offline startup before hello arrives (features = []): cached synced enabled pages are preserved.
        let offline = SidebarNavigationController()
        offline.bind(group: group, linkID: nil, api: hub.client)
        for _ in 0..<40 where offline.effectiveSidebarEnabled(features: []).isEmpty {
            try await Task.sleep(for: .milliseconds(25))
        }
        #expect(offline.negotiatedV2)
        #expect(offline.effectiveSidebarEnabled(features: []) == [SidebarNavigationCatalog.inbox, SidebarNavigationCatalog.knowledge])

        // 3. If an authoritative live hello later proves the hub lacks v2, controller falls back to local opt-in set.
        offline.noteHubFeatures(["navigation_sidebar_visibility_v1"], authoritative: true)
        #expect(!offline.negotiatedV2)
        #expect(offline.effectiveSidebarEnabled(features: ["navigation_sidebar_visibility_v1"]).isEmpty)
    }

    /// Meetings is offered with its library (`RecordingModule.showsLibrary`: a current grant, or meetings to read) or
    /// while a recording runs (#15214, #28869). Starred and Terminal keep their own checks (`starred_messages`,
    /// `pane_home_space`), and the editable catalog's pages do not change.
    @Test func meetingsFollowsTheLibraryAndTheRecorderAndNothingElseChanges() {
        func places(showsLibrary: Bool, runs: Bool = false) -> SidebarPlaceAvailability {
            SidebarPlaceAvailability(showsLibrary: showsLibrary, recordingRuns: runs)
        }
        let off = places(showsLibrary: false)
        #expect(!off.offers("recordings"))
        #expect(places(showsLibrary: false, runs: true).offers("recordings"), "a running recording keeps its way back")
        #expect(places(showsLibrary: true).offers("recordings"), "a grant, or meetings to read")
        #expect(SidebarPlaceAvailability.allOffered == places(showsLibrary: true))
        for key in ["starred", "terminal", "published-pages", "inbox", "routines", "kb", "machines"] {
            #expect(off.offers(key), "\(key) keeps its own check")
        }

        // What the app reads: the library's own rule (a current grant, or meetings to read) and the recorder.
        #expect(SidebarPlaceAvailability.current
            == places(showsLibrary: RecordingModule.showsLibrary, runs: RecordingCapture.shared.state != .idle))

        // The editable catalog has no Meetings page: Starred still follows only its own flag there.
        func catalog(starred: Bool) -> [SidebarNavigationCatalog.PageItem] {
            SidebarNavigationCatalog.availablePages(hasMessages: false, hasStarred: starred, hasTodos: true, todosSplit: false,
                                                    hasPersonalTodos: false, hasHealth: false, extensionPages: [])
        }
        let pages = catalog(starred: true)
        #expect(pages.contains { $0.id == SidebarNavigationCatalog.starred })
        #expect(!catalog(starred: false).contains { $0.id == SidebarNavigationCatalog.starred })
        #expect(!pages.contains { $0.id.rawValue == "recordings" })

        // Edit Pages' hidden list: Meetings is listed only while the hub offers it; Terminal stays as it was.
        let inbox = SidebarNavigationCatalog.inbox
        let recordings = NavigationPageID(rawValue: "recordings")
        let terminal = NavigationPageID(rawValue: "terminal")
        let omitted: Set<NavigationPageID> = [inbox, recordings, terminal]
        let offered = SidebarNavigationCatalog.EditorPages(pages, arrangement: NavigationArrangement(), omitted: omitted)
        #expect(offered.hidden.contains { $0.id == inbox })
        #expect(offered.hidden.contains { $0.id == recordings })
        #expect(offered.hidden.contains { $0.id == terminal })
        let notOffered = SidebarNavigationCatalog.EditorPages(pages, arrangement: NavigationArrangement(), omitted: omitted,
                                                              places: off)
        #expect(notOffered.hidden.contains { $0.id == inbox })
        #expect(!notOffered.hidden.contains { $0.id == recordings })
        #expect(notOffered.hidden.contains { $0.id == terminal })
        #expect(notOffered.pages.map(\.id) == offered.pages.map(\.id))
    }

    @Test func explicitHiddenWinsOverShownAndRequiresOptInForBuiltIns() {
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
        // Without sidebar_enabled, all built-in pages remain hidden even with pages.shown set.
        #expect(SidebarNavigationCatalog.visiblePages(catalog, using: arrangement).isEmpty)

        let enabled: Set<NavigationPageID> = [
            SidebarNavigationCatalog.routines,
            SidebarNavigationCatalog.inbox,
            SidebarNavigationCatalog.todos,
        ]
        let visible = SidebarNavigationCatalog.visiblePages(catalog, using: arrangement, sidebarEnabled: enabled)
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
        let visible = SidebarNavigationCatalog.visiblePages(
            catalog,
            using: arrangement,
            sidebarEnabled: [SidebarNavigationCatalog.tasks, personal]
        ).map(\.id)
        #expect(visible.contains(SidebarNavigationCatalog.tasks))
        #expect(!visible.contains(personal))
    }

    private static func healthPlace() throws -> ExtensionUIPlace {
        try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
    }

    @Test func healthExtensionInstalledDefaultsHiddenUntilExtensionKeyEnabled() throws {
        let healthHome = try Self.healthPlace()
        let installed = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        let health = try #require(installed.first { $0.id == SidebarNavigationCatalog.health })
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        #expect(health.isExtension)
        #expect(!health.defaultVisible)
        #expect(installed.filter {
            $0.id == SidebarNavigationCatalog.health || $0.id == healthHomeID
        }.count == 1)

        let enabledWithoutHealth = Set([
            "home", "inbox", "todos", "tasks", "personal-todos", "kb", "machines", "routines", "settings",
        ].map { NavigationPageID(rawValue: $0) })
        let enabledWithLegacyHealth = enabledWithoutHealth.union([SidebarNavigationCatalog.health])
        let enabledWithHealthHome = enabledWithoutHealth.union([healthHomeID])
        let webShown = NavigationArrangement(shown: [healthHomeID])

        // Under v2, installed Health extension is hidden by default until p:health/home (or legacy health) is enabled,
        // even when pages.shown mentions p:health/home.
        #expect(!SidebarNavigationCatalog.visiblePages(installed, using: NavigationArrangement()).contains {
            $0.id == SidebarNavigationCatalog.health
        })
        #expect(!SidebarNavigationCatalog.visiblePages(
            installed, using: webShown, sidebarEnabled: enabledWithoutHealth
        ).contains { $0.id == SidebarNavigationCatalog.health })
        #expect(SidebarNavigationCatalog.visiblePages(
            installed, using: NavigationArrangement(), sidebarEnabled: enabledWithLegacyHealth
        ).contains { $0.id == SidebarNavigationCatalog.health })
        #expect(SidebarNavigationCatalog.visiblePages(
            installed, using: NavigationArrangement(), sidebarEnabled: enabledWithHealthHome
        ).contains { $0.id == SidebarNavigationCatalog.health })

        let defaultEditor = SidebarNavigationCatalog.EditorPages(
            installed, arrangement: NavigationArrangement(), omitted: [], enabled: enabledWithoutHealth
        )
        #expect(defaultEditor.hidden.contains { $0.id == SidebarNavigationCatalog.health })
        #expect(!defaultEditor.pages.contains { $0.id == SidebarNavigationCatalog.health })

        let legacyHealthEditor = SidebarNavigationCatalog.EditorPages(
            installed, arrangement: NavigationArrangement(), omitted: [], enabled: enabledWithLegacyHealth
        )
        #expect(legacyHealthEditor.pages.contains { $0.id == SidebarNavigationCatalog.health })
        #expect(!legacyHealthEditor.hidden.contains { $0.id == SidebarNavigationCatalog.health })

        let enabledEditor = SidebarNavigationCatalog.EditorPages(
            installed, arrangement: NavigationArrangement(), omitted: [], enabled: enabledWithHealthHome
        )
        #expect(enabledEditor.pages.contains { $0.id == SidebarNavigationCatalog.health })
        #expect(!enabledEditor.hidden.contains { $0.id == SidebarNavigationCatalog.health })

        let omittedP = SidebarNavigationCatalog.EditorPages(
            installed, arrangement: NavigationArrangement(),
            omitted: [healthHomeID], enabled: enabledWithHealthHome
        )
        #expect(omittedP.hidden.contains { $0.id == SidebarNavigationCatalog.health })

        let omittedHealth = SidebarNavigationCatalog.EditorPages(
            installed, arrangement: NavigationArrangement(),
            omitted: [SidebarNavigationCatalog.health], enabled: enabledWithHealthHome
        )
        #expect(omittedHealth.hidden.contains { $0.id == SidebarNavigationCatalog.health })

        let explicitlyShown = SidebarNavigationCatalog.EditorPages(
            installed, arrangement: webShown,
            omitted: [SidebarNavigationCatalog.health], enabled: enabledWithHealthHome
        )
        #expect(explicitlyShown.pages.contains { $0.id == SidebarNavigationCatalog.health })
    }

    @Test func healthWithoutExtensionStaysHiddenUntilEnabled() throws {
        let legacy = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: []
        )
        let health = try #require(legacy.first { $0.id == SidebarNavigationCatalog.health })
        #expect(!health.isExtension)
        #expect(!health.defaultVisible)
        #expect(!SidebarNavigationCatalog.visiblePages(legacy, using: NavigationArrangement()).contains {
            $0.id == SidebarNavigationCatalog.health
        })
        #expect(SidebarNavigationCatalog.visiblePages(
            legacy, using: NavigationArrangement(), sidebarEnabled: [SidebarNavigationCatalog.health]
        ).contains { $0.id == SidebarNavigationCatalog.health })
        let editor = SidebarNavigationCatalog.EditorPages(
            legacy, arrangement: NavigationArrangement(), omitted: [], enabled: []
        )
        #expect(editor.hidden.contains { $0.id == SidebarNavigationCatalog.health })
        #expect(!editor.pages.contains { $0.id == SidebarNavigationCatalog.health })
    }

    @Test func healthExtensionRespectsWebHiddenAndOmittedPlacements() throws {
        let healthHome = try Self.healthPlace()
        let installed = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome

        let hiddenP = NavigationArrangement(hidden: [healthHomeID])
        #expect(!SidebarNavigationCatalog.visiblePages(
            installed, using: hiddenP, sidebarEnabled: [healthHomeID]
        ).contains { $0.id == health })

        let omittedP: Set<NavigationPageID> = [healthHomeID]
        #expect(!SidebarNavigationCatalog.visiblePages(
            installed, using: NavigationArrangement(shown: [health]),
            sidebarOmitted: omittedP, sidebarEnabled: [healthHomeID]
        ).contains { $0.id == health })

        let omittedHealth: Set<NavigationPageID> = [health]
        #expect(!SidebarNavigationCatalog.visiblePages(
            installed, using: NavigationArrangement(),
            sidebarOmitted: omittedHealth, sidebarEnabled: [healthHomeID]
        ).contains { $0.id == health })
        // Explicit p:health/home placement overrides legacy health omission ONLY when p:health/home is enabled.
        #expect(!SidebarNavigationCatalog.visiblePages(
            installed, using: NavigationArrangement(shown: [healthHomeID]),
            sidebarOmitted: omittedHealth, sidebarEnabled: []
        ).contains { $0.id == health })
        #expect(SidebarNavigationCatalog.visiblePages(
            installed, using: NavigationArrangement(shown: [healthHomeID]),
            sidebarOmitted: omittedHealth, sidebarEnabled: [healthHomeID]
        ).contains { $0.id == health })
        #expect(!SidebarNavigationCatalog.visiblePages(
            installed, using: NavigationArrangement(shown: [health], hidden: [healthHomeID]),
            sidebarEnabled: [healthHomeID]
        ).contains { $0.id == health })
    }

    @Test func uninstallingHealthExtensionReturnsToLegacyDefaultHidden() throws {
        let healthHome = try Self.healthPlace()
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let installed = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        #expect(!SidebarNavigationCatalog.visiblePages(installed, using: NavigationArrangement()).contains {
            $0.id == SidebarNavigationCatalog.health
        })
        #expect(SidebarNavigationCatalog.visiblePages(
            installed, using: NavigationArrangement(), sidebarEnabled: [healthHomeID]
        ).contains { $0.id == SidebarNavigationCatalog.health })
        let legacy = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: []
        )
        #expect(!SidebarNavigationCatalog.visiblePages(
            legacy, using: NavigationArrangement(shown: [healthHomeID]), sidebarEnabled: [healthHomeID]
        ).contains { $0.id == SidebarNavigationCatalog.health })
    }

    @Test func healthExtensionDefaultHiddenUntilEnabledAcrossControllerAndMore() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let features: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let state = HealthHubState(
            shown: [],
            enabled: ["home", "inbox", "todos", "tasks", "personal-todos", "kb", "machines", "routines", "settings"]
        )
        let hub = FakeHub()
        state.install(on: hub)
        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value
        #expect(!controller.snapshot.sidebarEnabled.contains(healthHomeID))

        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: true, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        func visibleHealth() -> Bool {
            SidebarNavigationCatalog.visiblePages(
                catalog,
                using: controller.confirmedArrangement,
                sidebarOmitted: controller.snapshot.sidebarOmitted,
                sidebarEnabled: controller.effectiveSidebarEnabled(features: features)
            ).contains { $0.id == health }
        }
        let card = MorePage.Card(
            id: health.rawValue, title: "Health", symbol: Theme.Icon.health,
            color: Theme.Hue.pink, target: .route(.health)
        )
        func moreIDs() -> [String] {
            MorePage.visibleCards(
                main: [card], away: [],
                omitting: controller.snapshot.sidebarOmitted,
                enabling: controller.effectiveSidebarEnabled(features: features),
                healthExtensionBacked: true,
                arrangement: controller.confirmedArrangement
            ).main.map(\.id)
        }

        // Installed Health extension stays hidden when sidebar_enabled lacks p:health/home,
        // even if pages.shown contains p:health/home.
        #expect(!visibleHealth())
        #expect(moreIDs().isEmpty)
        state.shown = [healthHomeID.rawValue]
        await controller.refresh()?.value
        #expect(!visibleHealth())
        #expect(moreIDs().isEmpty)

        // Enabling p:health/home shows Health in both sidebar and More.
        state.enabled.insert(healthHomeID.rawValue)
        await controller.refresh()?.value
        #expect(visibleHealth())
        #expect(moreIDs() == [health.rawValue])
    }

    @Test func healthExtensionHidePersistsAsDisableAndReenablesAcrossRestart() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let features: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let state = HealthHubState(shown: [healthHomeID.rawValue], enabled: ["inbox", healthHomeID.rawValue])
        let hub = FakeHub()
        state.install(on: hub)
        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        func visibleHealth(_ target: SidebarNavigationController) -> Bool {
            SidebarNavigationCatalog.visiblePages(
                catalog,
                using: target.confirmedArrangement,
                sidebarOmitted: target.snapshot.sidebarOmitted,
                sidebarEnabled: target.effectiveSidebarEnabled(features: features)
            ).contains { $0.id == health }
        }
        #expect(visibleHealth(controller))

        await controller.setPageVisible(
            health, visible: false, features: features, extensionPages: [healthHome]
        )?.value
        var patches = hub.sent("PATCH", Self.path)
        #expect(patches.count == 2)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[0].body))
            == ["op": "disable_page", "page": healthHomeID.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[1].body))
            == ["op": "omit_page", "page": healthHomeID.rawValue])
        #expect(!controller.snapshot.sidebarEnabled.contains(healthHomeID))
        #expect(controller.snapshot.sidebarOmitted == [healthHomeID])
        #expect(!visibleHealth(controller))

        // A fresh controller bound to the same hub state stays hidden after restart.
        let restarted = SidebarNavigationController()
        restarted.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: true)
        await restarted.refresh()?.value
        #expect(!restarted.snapshot.sidebarEnabled.contains(healthHomeID))
        #expect(!visibleHealth(restarted))

        await restarted.setPageVisible(
            health, visible: true, features: features, extensionPages: [healthHome]
        )?.value
        patches = hub.sent("PATCH", Self.path)
        #expect(patches.count == 4)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[2].body))
            == ["op": "enable_page", "page": healthHomeID.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[3].body))
            == ["op": "restore_page", "page": healthHomeID.rawValue])
        #expect(restarted.snapshot.sidebarEnabled.contains(healthHomeID))
        #expect(restarted.snapshot.sidebarOmitted.isEmpty)
        #expect(visibleHealth(restarted))
    }

    @Test func healthExtensionHideClearsLegacyEnabledAndStaysHiddenAfterRestart() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let features: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let state = HealthHubState(enabled: [healthHomeID.rawValue, health.rawValue, "inbox"])
        let hub = FakeHub()
        state.install(on: hub)
        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        func visibleHealth(_ target: SidebarNavigationController) -> Bool {
            SidebarNavigationCatalog.visiblePages(
                catalog,
                using: target.confirmedArrangement,
                sidebarOmitted: target.snapshot.sidebarOmitted,
                sidebarEnabled: target.effectiveSidebarEnabled(features: features)
            ).contains { $0.id == health }
        }
        #expect(visibleHealth(controller))

        await controller.setPageVisible(
            health, visible: false, features: features, extensionPages: [healthHome]
        )?.value
        let patches = hub.sent("PATCH", Self.path)
        #expect(patches.count == 3)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[0].body))
            == ["op": "disable_page", "page": healthHomeID.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[1].body))
            == ["op": "disable_page", "page": health.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[2].body))
            == ["op": "omit_page", "page": healthHomeID.rawValue])
        #expect(!controller.snapshot.sidebarEnabled.contains(healthHomeID))
        #expect(!controller.snapshot.sidebarEnabled.contains(health))
        #expect(!visibleHealth(controller))

        let restarted = SidebarNavigationController()
        restarted.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: true)
        await restarted.refresh()?.value
        #expect(!restarted.snapshot.sidebarEnabled.contains(healthHomeID))
        #expect(!restarted.snapshot.sidebarEnabled.contains(health))
        #expect(!visibleHealth(restarted))
    }

    @Test func healthExtensionEnableClearsExtensionAndLegacyOmissions() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let features: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let state = HealthHubState(
            omitted: [health.rawValue, healthHomeID.rawValue],
            enabled: ["inbox"]
        )
        let hub = FakeHub()
        state.install(on: hub)
        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        func visibleHealth(_ target: SidebarNavigationController) -> Bool {
            SidebarNavigationCatalog.visiblePages(
                catalog,
                using: target.confirmedArrangement,
                sidebarOmitted: target.snapshot.sidebarOmitted,
                sidebarEnabled: target.effectiveSidebarEnabled(features: features)
            ).contains { $0.id == health }
        }
        #expect(!visibleHealth(controller))

        await controller.setPageVisible(
            health, visible: true, features: features, extensionPages: [healthHome]
        )?.value
        let patches = hub.sent("PATCH", Self.path)
        #expect(patches.count == 3)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[0].body))
            == ["op": "enable_page", "page": healthHomeID.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[1].body))
            == ["op": "restore_page", "page": healthHomeID.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[2].body))
            == ["op": "restore_page", "page": health.rawValue])
        #expect(controller.snapshot.sidebarEnabled.contains(healthHomeID))
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(visibleHealth(controller))
    }

    @Test func healthExtensionResetReturnsBothInstalledAndLegacyDefaultHidden() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let features: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let state = HealthHubState(
            shown: [],
            omitted: [],
            enabled: [healthHomeID.rawValue, health.rawValue, "inbox"]
        )
        let hub = FakeHub()
        state.install(on: hub)
        let controller = SidebarNavigationController()
        controller.bind(group: "", linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        let installed = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        let legacy = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: []
        )
        #expect(SidebarNavigationCatalog.visiblePages(
            installed, using: controller.confirmedArrangement,
            sidebarOmitted: controller.snapshot.sidebarOmitted,
            sidebarEnabled: controller.effectiveSidebarEnabled(features: features)
        ).contains { $0.id == health })

        await controller.resetSidebarVisibility(features: features)?.value
        let put = try #require(hub.sent("PUT", Self.path).last)
        let putBody = try #require(put.body)
        let body = try #require(JSONSerialization.jsonObject(with: putBody) as? [String: Any])
        #expect(Set(body.keys) == ["sidebar_enabled", "sidebar_omitted"])
        #expect(body["sidebar_enabled"] as? [String] == [])
        #expect(body["sidebar_omitted"] as? [String] == [])
        #expect(controller.snapshot.sidebarEnabled.isEmpty)
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(!SidebarNavigationCatalog.visiblePages(
            installed, using: controller.confirmedArrangement,
            sidebarOmitted: controller.snapshot.sidebarOmitted,
            sidebarEnabled: controller.snapshot.sidebarEnabled
        ).contains { $0.id == health })
        #expect(!SidebarNavigationCatalog.visiblePages(
            legacy, using: controller.confirmedArrangement,
            sidebarOmitted: controller.snapshot.sidebarOmitted,
            sidebarEnabled: controller.snapshot.sidebarEnabled
        ).contains { $0.id == health })
    }

    @Test func healthExtensionCatalogUsesExtensionKeyAndResolvesPinsBothWays() throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let installed = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        let item = try #require(installed.first { $0.id == health })
        #expect(SidebarNavigationCatalog.arrangementKey(for: item) == healthHomeID)
        #expect(SidebarNavigationCatalog.visibility(of: item, in: NavigationArrangement(hidden: [healthHomeID])) == .hidden)
        #expect(SidebarNavigationCatalog.visibility(of: item, in: NavigationArrangement(shown: [healthHomeID])) == .shown)
        #expect(SidebarNavigationCatalog.resolve(health, in: installed)?.id == health)
        #expect(SidebarNavigationCatalog.resolve(healthHomeID, in: installed)?.id == health)

        let extensionOnly = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: false, extensionPages: [healthHome]
        )
        #expect(extensionOnly.contains { $0.id == healthHomeID })
        #expect(SidebarNavigationCatalog.resolve(health, in: extensionOnly)?.id == healthHomeID)

        let omittedPEditor = SidebarNavigationCatalog.EditorPages(
            installed, arrangement: NavigationArrangement(), omitted: [healthHomeID], enabled: []
        )
        #expect(omittedPEditor.hidden.filter { $0.id == health }.count == 1)
        #expect(omittedPEditor.pages.filter { $0.id == health }.isEmpty)

        let card = MorePage.Card(
            id: health.rawValue, title: "Health", symbol: Theme.Icon.health,
            color: Theme.Hue.pink, target: .route(.health)
        )
        #expect(MorePage.visibleCards(
            main: [card], away: [], omitting: [], enabling: [], healthExtensionBacked: true
        ).main.isEmpty)
        #expect(MorePage.visibleCards(
            main: [card], away: [], omitting: [healthHomeID], enabling: [healthHomeID], healthExtensionBacked: true
        ).main.isEmpty)
        #expect(MorePage.visibleCards(
            main: [card], away: [], omitting: [health], enabling: [healthHomeID], healthExtensionBacked: true
        ).main.isEmpty)
        #expect(MorePage.visibleCards(
            main: [card], away: [], omitting: [health], enabling: [healthHomeID], healthExtensionBacked: true,
            arrangement: NavigationArrangement(shown: [healthHomeID])
        ).main.map(\.id) == [health.rawValue])
    }

    @Test func healthExtensionLegacyOmissionWinsOverLegacyPlacement() throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let installed = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        let omittedHealth: Set<NavigationPageID> = [health]
        let enabledHome: Set<NavigationPageID> = [healthHomeID]

        // Only explicit p:health/home shown/hidden overrides legacy health omission, matching Web.
        let legacyShown = NavigationArrangement(shown: [health])
        #expect(!SidebarNavigationCatalog.visiblePages(
            installed, using: legacyShown, sidebarOmitted: omittedHealth, sidebarEnabled: enabledHome
        ).contains { $0.id == health })
        #expect(!SidebarNavigationCatalog.showsEntry(
            "health", omitting: omittedHealth, enabling: enabledHome, healthExtensionBacked: true, arrangement: legacyShown
        ))

        let legacyHidden = NavigationArrangement(hidden: [health])
        #expect(!SidebarNavigationCatalog.visiblePages(
            installed, using: legacyHidden, sidebarOmitted: omittedHealth, sidebarEnabled: enabledHome
        ).contains { $0.id == health })

        let card = MorePage.Card(
            id: health.rawValue, title: "Health", symbol: Theme.Icon.health,
            color: Theme.Hue.pink, target: .route(.health)
        )
        let cards = MorePage.visibleCards(
            main: [card], away: [card], omitting: omittedHealth, enabling: enabledHome,
            healthExtensionBacked: true, arrangement: legacyHidden
        )
        #expect(cards.main.isEmpty)
        #expect(cards.away.isEmpty, "Omitted Health never stays in More's Put Away list")
        #expect(SidebarNavigationCatalog.EditorPages(
            installed, arrangement: legacyShown, omitted: omittedHealth, enabled: enabledHome
        ).hidden.contains { $0.id == health })
    }

    @Test func healthExtensionHideClearsV1LocalEnabledAfterUninstallAndRestart() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let v1: Set<String> = [NavigationSidebarVisibility.v1Feature]
        let group = "health-local-\(UUID().uuidString)"
        let localKey = SidebarNavigationController.localEnabledCacheKey(group: group)
        let syncedKey = SidebarNavigationController.syncedCacheKey(group: group)
        defer {
            StateCache.remove(localKey)
            StateCache.remove(syncedKey)
        }
        let state = HealthHubState()
        let hub = FakeHub()
        state.install(on: hub)
        let controller = SidebarNavigationController()
        controller.bind(group: group, linkID: nil, api: hub.client, hasFullAccess: true)
        controller.noteHubFeatures(v1, authoritative: true)
        await controller.refresh()?.value

        // v1 hub: enabling Health stores a device-local opt-in.
        _ = controller.setPageVisible(health, visible: true, features: v1)
        await CacheWrites.drain()
        #expect(controller.localEnabledPages.contains(health))
        #expect(StateCache.load(localKey, as: [String].self)?.contains(health.rawValue) == true)

        // Install the official Health extension and hide it.
        await controller.setPageVisible(
            health, visible: false, features: v1, extensionPages: [healthHome]
        )?.value
        await CacheWrites.drain()
        #expect(!controller.localEnabledPages.contains(health))
        #expect(StateCache.load(localKey, as: [String].self)?.contains(health.rawValue) != true)
        #expect(controller.snapshot.sidebarOmitted == [SidebarNavigationCatalog.healthExtensionHome])

        // Uninstall the extension and restart: legacy Health must stay hidden.
        let restarted = SidebarNavigationController()
        restarted.bind(group: group, linkID: nil, api: hub.client, hasFullAccess: true)
        restarted.noteHubFeatures(v1, authoritative: true)
        await restarted.refresh()?.value
        try await Task.sleep(for: .milliseconds(120))
        #expect(!restarted.localEnabledPages.contains(health))
        #expect(!restarted.effectiveSidebarEnabled(features: v1).contains(health))

        let legacy = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: []
        )
        #expect(!SidebarNavigationCatalog.visiblePages(
            legacy,
            using: restarted.confirmedArrangement,
            sidebarOmitted: restarted.snapshot.sidebarOmitted,
            sidebarEnabled: restarted.effectiveSidebarEnabled(features: v1)
        ).contains { $0.id == health })
    }

    @Test func healthExtensionHideMidFlightHubSwitchNeverWritesFollowUpToOldHub() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let features: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let oldGroup = "health-gate-hide-old-\(UUID().uuidString)"
        let newGroup = "health-gate-hide-new-\(UUID().uuidString)"
        defer {
            for group in [oldGroup, newGroup] {
                StateCache.remove(SidebarNavigationController.syncedCacheKey(group: group))
                StateCache.remove(SidebarNavigationController.localEnabledCacheKey(group: group))
            }
        }
        let oldState = HealthHubState(enabled: [healthHomeID.rawValue, health.rawValue])
        let hub = FakeHub(url: "https://old.invalid")
        oldState.install(on: hub)
        let gate = AsyncGate()
        var patchCount = 0
        hub.onAsync("PATCH", Self.path) { req in
            patchCount += 1
            if patchCount == 1 { return await gate.wait() }
            return try oldState.patch(req)
        }
        let controller = SidebarNavigationController()
        controller.bind(group: oldGroup, linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        let task = controller.setPageVisible(
            health, visible: false, features: features, extensionPages: [healthHome]
        )
        await gate.arrived()

        let next = FakeHub(url: "https://new.invalid")
        next.on("GET", Self.path, json: #"{"pages":{"order":["inbox"],"shown":[],"hidden":[]},"sidebar_omitted":[],"sidebar_enabled":[]}"#)
        controller.bind(group: newGroup, linkID: nil, api: next.client, hasFullAccess: true)
        await controller.refresh()?.value

        gate.resume(Data(#"{"sidebar_enabled":["health"]}"#.utf8))
        await task?.value
        #expect(hub.sent("PATCH", Self.path).count == 1, "Old hub must not receive the follow-up disable_page")
        #expect(next.sent("PATCH", Self.path).isEmpty)
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(controller.updatingEntry == nil)
    }

    @Test func healthExtensionRestoreMidFlightHubSwitchNeverWritesFollowUpToOldHub() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let features: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let oldGroup = "health-gate-show-old-\(UUID().uuidString)"
        let newGroup = "health-gate-show-new-\(UUID().uuidString)"
        defer {
            for group in [oldGroup, newGroup] {
                StateCache.remove(SidebarNavigationController.syncedCacheKey(group: group))
                StateCache.remove(SidebarNavigationController.localEnabledCacheKey(group: group))
            }
        }
        let oldState = HealthHubState(omitted: [health.rawValue, healthHomeID.rawValue])
        let hub = FakeHub(url: "https://old.invalid")
        oldState.install(on: hub)
        let gate = AsyncGate()
        var patchCount = 0
        hub.onAsync("PATCH", Self.path) { req in
            patchCount += 1
            if patchCount == 1 { return await gate.wait() }
            return try oldState.patch(req)
        }
        let controller = SidebarNavigationController()
        controller.bind(group: oldGroup, linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        let task = controller.setPageVisible(
            health, visible: true, features: features, extensionPages: [healthHome]
        )
        await gate.arrived()

        let next = FakeHub(url: "https://new.invalid")
        next.on("GET", Self.path, json: #"{"pages":{"order":["inbox"],"shown":[],"hidden":[]},"sidebar_omitted":[],"sidebar_enabled":[]}"#)
        controller.bind(group: newGroup, linkID: nil, api: next.client, hasFullAccess: true)
        await controller.refresh()?.value

        gate.resume(Data(#"{"sidebar_enabled":["p:health/home"]}"#.utf8))
        await task?.value
        #expect(hub.sent("PATCH", Self.path).count == 1, "Old hub must not receive the follow-up restore_page")
        #expect(next.sent("PATCH", Self.path).isEmpty)
        #expect(controller.snapshot.sidebarOmitted.isEmpty)
        #expect(controller.updatingEntry == nil)
    }

    @Test func healthExtensionHideSecondStepFailureKeepsFirstEffectAndSurfacesFailure() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let features: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let group = "health-hide-fail2-\(UUID().uuidString)"
        defer {
            StateCache.remove(SidebarNavigationController.syncedCacheKey(group: group))
            StateCache.remove(SidebarNavigationController.localEnabledCacheKey(group: group))
        }
        let state = HealthHubState(enabled: [healthHomeID.rawValue, health.rawValue])
        let hub = FakeHub()
        state.install(on: hub)
        hub.on("PATCH", Self.path) { req in
            let fields = try JSONDecoder().decode([String: String].self, from: try #require(req.body))
            if fields["op"] == "disable_page", fields["page"] == health.rawValue {
                throw APIError(status: 503, message: "Unavailable")
            }
            return try state.patch(req)
        }
        let controller = SidebarNavigationController()
        controller.bind(group: group, linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        await controller.setPageVisible(
            health, visible: false, features: features, extensionPages: [healthHome]
        )?.value
        let patches = hub.sent("PATCH", Self.path)
        #expect(patches.count == 2)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[0].body))
            == ["op": "disable_page", "page": healthHomeID.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[1].body))
            == ["op": "disable_page", "page": health.rawValue])
        #expect(controller.sidebarFailure == .httpStatus(503))
        #expect(controller.updatingEntry == nil)
        #expect(!controller.snapshot.sidebarEnabled.contains(healthHomeID))
        #expect(controller.snapshot.sidebarEnabled.contains(health))
        #expect(!controller.localEnabledPages.contains(healthHomeID))
        #expect(!controller.localEnabledPages.contains(health))
    }

    @Test func healthExtensionRestoreSecondStepFailureKeepsFirstEffectAndSurfacesFailure() async throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHomeID = SidebarNavigationCatalog.healthExtensionHome
        let features: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let group = "health-show-fail2-\(UUID().uuidString)"
        defer {
            StateCache.remove(SidebarNavigationController.syncedCacheKey(group: group))
            StateCache.remove(SidebarNavigationController.localEnabledCacheKey(group: group))
        }
        let state = HealthHubState(omitted: [health.rawValue, healthHomeID.rawValue])
        let hub = FakeHub()
        state.install(on: hub)
        hub.on("PATCH", Self.path) { req in
            let fields = try JSONDecoder().decode([String: String].self, from: try #require(req.body))
            if fields["op"] == "restore_page", fields["page"] == health.rawValue {
                throw APIError(status: 503, message: "Unavailable")
            }
            return try state.patch(req)
        }
        let controller = SidebarNavigationController()
        controller.bind(group: group, linkID: nil, api: hub.client, hasFullAccess: true)
        await controller.refresh()?.value

        let catalog = SidebarNavigationCatalog.availablePages(
            hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
            hasPersonalTodos: false, hasHealth: true, extensionPages: [healthHome]
        )
        func visibleHealth() -> Bool {
            SidebarNavigationCatalog.visiblePages(
                catalog,
                using: controller.confirmedArrangement,
                sidebarOmitted: controller.snapshot.sidebarOmitted,
                sidebarEnabled: controller.effectiveSidebarEnabled(features: features)
            ).contains { $0.id == health }
        }
        #expect(!visibleHealth())

        await controller.setPageVisible(
            health, visible: true, features: features, extensionPages: [healthHome]
        )?.value
        let patches = hub.sent("PATCH", Self.path)
        #expect(patches.count == 3)
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[0].body))
            == ["op": "enable_page", "page": healthHomeID.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[1].body))
            == ["op": "restore_page", "page": healthHomeID.rawValue])
        #expect(try JSONDecoder().decode([String: String].self, from: try #require(patches[2].body))
            == ["op": "restore_page", "page": health.rawValue])
        #expect(controller.sidebarFailure == .httpStatus(503))
        #expect(controller.updatingEntry == nil)
        #expect(controller.snapshot.sidebarEnabled.contains(healthHomeID))
        #expect(controller.snapshot.sidebarOmitted == [health])
        #expect(!visibleHealth())
    }

    /// Independent translation of Web `projectLegacyHealthOmitted` and extension visibility defaults.
    /// This is the oracle for the correct production rule only; precedence mutants are exercised by injecting a
    /// mutated `HealthExtensionPlacementRule` into the real catalog/More paths, never by varying this helper.
    private static func expectedHealthPlacement(
        installed: Bool,
        omitted: Set<NavigationPageID>,
        shown: Set<NavigationPageID>,
        hidden: Set<NavigationPageID>,
        enabled: Set<NavigationPageID>
    ) -> (visible: Bool, more: String) {
        let health = SidebarNavigationCatalog.health
        let home = SidebarNavigationCatalog.healthExtensionHome
        if installed {
            let explicit = shown.contains(home) || hidden.contains(home)
            let notOmitted: Bool
            if omitted.contains(home) {
                notOmitted = false
            } else if omitted.contains(health) {
                notOmitted = explicit
            } else {
                notOmitted = true
            }
            let included = notOmitted && (enabled.contains(home) || enabled.contains(health))
            let visibilityHidden = hidden.contains(home)
                || (!shown.contains(home) && hidden.contains(health))
            let more = !included ? "none" : (visibilityHidden ? "away" : "main")
            return (included && !visibilityHidden, more)
        }
        let included = !omitted.contains(health) && enabled.contains(health)
        let visibilityHidden = hidden.contains(health)
        let more = !included ? "none" : (visibilityHidden ? "away" : "main")
        return (included && !visibilityHidden, more)
    }

    @Test func healthExtensionPlacementMatchesWebSpecAcrossSeededMatrix() throws {
        let healthHome = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let home = SidebarNavigationCatalog.healthExtensionHome
        var legacyShownIgnoredCount = 0
        var explicitExtensionOverrideCount = 0
        var mutantPrecedenceCaught = 0
        var mutantVisibleCaught = 0
        var mutantMoreCaught = 0
        // Third mutant: inherit the production explicit-placement rule, then wrongly treat legacy `health`
        // shown/hidden as an explicit override. It is injected into the real catalog and More paths below.
        let legacyPlacementMutant = HealthExtensionPlacementRule { arrangement in
            let legacyExplicit = { (ids: [NavigationPageID]) in
                ids.contains { id in
                    id == health || NavigationSidebarVisibility.canonicalPageID(id) == health
                }
            }
            return HealthExtensionPlacementRule.production.hasExplicitPlacement(arrangement)
                || legacyExplicit(arrangement.shown)
                || legacyExplicit(arrangement.hidden)
        }
        for seed in [UInt64(1), 7, 42, 2026, 0xC0FFEE] {
            var rng = SplitMix64(seed: seed)
            for _ in 0..<160 {
                let installed = rng.bool()
                let omittedMask = rng.int(16)
                var omitted: Set<NavigationPageID> = []
                if omittedMask & 1 != 0 { omitted.insert(health) }
                if omittedMask & 2 != 0 { omitted.insert(home) }
                let shownMask = rng.int(16)
                var shown: Set<NavigationPageID> = []
                if shownMask & 1 != 0 { shown.insert(health) }
                if shownMask & 2 != 0 { shown.insert(home) }
                let hiddenMask = rng.int(16)
                var hidden: Set<NavigationPageID> = []
                if hiddenMask & 1 != 0 { hidden.insert(health) }
                if hiddenMask & 2 != 0 { hidden.insert(home) }
                var enabled: Set<NavigationPageID> = []
                if rng.bool() { enabled.insert(health) }
                if rng.bool() { enabled.insert(home) }

                let catalog = SidebarNavigationCatalog.availablePages(
                    hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
                    hasPersonalTodos: false, hasHealth: true,
                    extensionPages: installed ? [healthHome] : []
                )
                let arrangement = NavigationArrangement(
                    order: [home, health], shown: Array(shown), hidden: Array(hidden)
                )
                let spec = Self.expectedHealthPlacement(
                    installed: installed, omitted: omitted, shown: shown, hidden: hidden, enabled: enabled
                )
                let visible = SidebarNavigationCatalog.visiblePages(
                    catalog, using: arrangement, sidebarOmitted: omitted, sidebarEnabled: enabled
                ).contains { $0.id == health }
                #expect(visible == spec.visible,
                        "seed \(seed) installed \(installed) omitted \(omitted) shown \(shown) hidden \(hidden)")

                let card = MorePage.Card(
                    id: health.rawValue, title: "Health", symbol: Theme.Icon.health,
                    color: Theme.Hue.pink, target: .route(.health)
                )
                let page = try #require(catalog.first { $0.id == health })
                let putAway = SidebarNavigationCatalog.visibility(of: page, in: arrangement) == .hidden
                let cards = MorePage.visibleCards(
                    main: putAway ? [] : [card], away: putAway ? [card] : [],
                    omitting: omitted, enabling: enabled,
                    healthExtensionBacked: installed, arrangement: arrangement
                )
                let actualGroup: String
                if cards.main.contains(where: { $0.id == health.rawValue }) {
                    actualGroup = "main"
                } else if cards.away.contains(where: { $0.id == health.rawValue }) {
                    actualGroup = "away"
                } else {
                    actualGroup = "none"
                }
                #expect(actualGroup == spec.more,
                        "seed \(seed) installed \(installed) omitted \(omitted) shown \(shown) hidden \(hidden)")

                if installed, omitted.contains(health), shown.contains(health),
                   !shown.contains(home), !hidden.contains(home), !omitted.contains(home), !spec.visible {
                    legacyShownIgnoredCount += 1
                }
                if installed, omitted.contains(health), shown.contains(home), spec.visible {
                    explicitExtensionOverrideCount += 1
                }
                // Run the mutant through the real production decision paths with the injected rule.
                let mutantVisible = SidebarNavigationCatalog.visiblePages(
                    catalog, using: arrangement, sidebarOmitted: omitted, sidebarEnabled: enabled,
                    placementRule: legacyPlacementMutant
                ).contains { $0.id == health }
                let mutantCards = MorePage.visibleCards(
                    main: putAway ? [] : [card], away: putAway ? [card] : [],
                    omitting: omitted, enabling: enabled,
                    healthExtensionBacked: installed, arrangement: arrangement,
                    placementRule: legacyPlacementMutant
                )
                let mutantGroup: String
                if mutantCards.main.contains(where: { $0.id == health.rawValue }) {
                    mutantGroup = "main"
                } else if mutantCards.away.contains(where: { $0.id == health.rawValue }) {
                    mutantGroup = "away"
                } else {
                    mutantGroup = "none"
                }
                let mutantCaughtVisible = mutantVisible != spec.visible
                let mutantCaughtMore = mutantGroup != spec.more
                if mutantCaughtVisible { mutantVisibleCaught += 1 }
                if mutantCaughtMore { mutantMoreCaught += 1 }
                if mutantCaughtVisible || mutantCaughtMore { mutantPrecedenceCaught += 1 }
            }
        }
        #expect(legacyShownIgnoredCount > 0,
                "Anti-vacuity: legacy health shown must not override legacy health omission")
        #expect(explicitExtensionOverrideCount > 0,
                "Anti-vacuity: explicit p:health/home shown must override legacy health omission")
        #expect(mutantPrecedenceCaught > 0,
                "Oracle must catch a mutant that treats legacy health placement as explicit")
        #expect(mutantVisibleCaught > 0,
                "Anti-vacuity: the real sidebar visiblePages path must expose the precedence mutant")
        #expect(mutantMoreCaught > 0,
                "Anti-vacuity: the real More visibleCards path must expose the precedence mutant")
    }

    @Test func healthExtensionTwoStepPolicyMatchesFenceSpecAndCatchesMutants() {
        let health = SidebarNavigationCatalog.health
        let home = SidebarNavigationCatalog.healthExtensionHome
        typealias Step = HealthExtensionVisibilityPolicy.Step
        struct Policy {
            let first: (Bool, Set<NavigationPageID>, Bool, Bool) -> Step?
            let followUp: (Bool, Set<NavigationPageID>, Set<NavigationPageID>, Bool, Bool) -> Step?
            let fence: (UInt64, UInt64) -> Bool
        }
        let real = Policy(
            first: HealthExtensionVisibilityPolicy.firstStep,
            followUp: HealthExtensionVisibilityPolicy.followUpStep,
            fence: HealthExtensionVisibilityPolicy.allowsFollowUp
        )
        let unfenced = Policy(
            first: HealthExtensionVisibilityPolicy.firstStep,
            followUp: HealthExtensionVisibilityPolicy.followUpStep,
            fence: { _, _ in true }
        )
        let noLegacyRestore = Policy(
            first: HealthExtensionVisibilityPolicy.firstStep,
            followUp: { visible, omitted, enabled, canV1, canV2 in
                if visible {
                    return canV1 && omitted.contains(home) ? .restoreHealthHome : nil
                }
                return enabled.contains(health) && canV2 ? .disableLegacyHealth : nil
            },
            fence: HealthExtensionVisibilityPolicy.allowsFollowUp
        )
        func applyStep(_ step: Step, omitted: inout Set<NavigationPageID>, enabled: inout Set<NavigationPageID>) {
            switch step {
            case .enableHealthHome: enabled.insert(home)
            case .disableHealthHome: enabled.remove(home)
            case .restoreHealthHome: omitted.remove(home)
            case .restoreLegacyHealth: omitted.remove(health)
            case .omitHealthHome: omitted.insert(home)
            case .disableLegacyHealth: enabled.remove(health)
            }
        }
        func spec(
            visible: Bool, omitted: Set<NavigationPageID>, enabled: Set<NavigationPageID>,
            canV2: Bool, captured: UInt64, current: UInt64
        ) -> [Step] {
            var o = omitted
            var e = enabled
            var steps: [Step] = []
            let first: Step?
            if canV2 {
                first = visible ? .enableHealthHome : .disableHealthHome
            } else if visible {
                first = o.contains(home) ? .restoreHealthHome : (o.contains(health) ? .restoreLegacyHealth : nil)
            } else {
                first = .omitHealthHome
            }
            guard let first else { return [] }
            steps.append(first)
            applyStep(first, omitted: &o, enabled: &e)
            guard captured == current else { return steps }
            if visible {
                if o.contains(home) {
                    steps.append(.restoreHealthHome)
                    applyStep(.restoreHealthHome, omitted: &o, enabled: &e)
                }
                if o.contains(health) {
                    steps.append(.restoreLegacyHealth)
                    applyStep(.restoreLegacyHealth, omitted: &o, enabled: &e)
                }
            } else {
                if e.contains(health) && canV2 {
                    steps.append(.disableLegacyHealth)
                    applyStep(.disableLegacyHealth, omitted: &o, enabled: &e)
                }
                if !o.contains(home) {
                    steps.append(.omitHealthHome)
                    applyStep(.omitHealthHome, omitted: &o, enabled: &e)
                }
            }
            return steps
        }
        func run(
            _ policy: Policy, visible: Bool, omitted: Set<NavigationPageID>,
            enabled: Set<NavigationPageID>, canV2: Bool, captured: UInt64, current: UInt64
        ) -> [Step] {
            var o = omitted
            var e = enabled
            guard let first = policy.first(visible, o, true, canV2) else { return [] }
            var steps = [first]
            var attempted: Set<Step> = [first]
            applyStep(first, omitted: &o, enabled: &e)
            while policy.fence(captured, current),
                  let next = policy.followUp(visible, o, e, true, canV2),
                  !attempted.contains(next) {
                attempted.insert(next)
                steps.append(next)
                applyStep(next, omitted: &o, enabled: &e)
            }
            return steps
        }
        var unfencedCaught = 0
        var noLegacyRestoreCaught = 0
        var multiStepCases = 0
        for seed in [UInt64(1), 7, 42, 2026, 0xC0FFEE] {
            var rng = SplitMix64(seed: seed)
            for _ in 0..<120 {
                let visible = rng.bool()
                var omitted: Set<NavigationPageID> = []
                if rng.bool() { omitted.insert(home) }
                if rng.bool() { omitted.insert(health) }
                var enabled: Set<NavigationPageID> = []
                if rng.bool() { enabled.insert(health) }
                if rng.bool() { enabled.insert(home) }
                let canV2 = rng.bool()
                let captured: UInt64 = 3
                let current: UInt64 = rng.bool() ? 3 : 4
                let expected = spec(
                    visible: visible, omitted: omitted, enabled: enabled,
                    canV2: canV2, captured: captured, current: current
                )
                #expect(run(real, visible: visible, omitted: omitted, enabled: enabled,
                            canV2: canV2, captured: captured, current: current) == expected)
                if expected.count >= 2 { multiStepCases += 1 }
                if run(unfenced, visible: visible, omitted: omitted, enabled: enabled,
                       canV2: canV2, captured: captured, current: current) != expected {
                    unfencedCaught += 1
                }
                if run(noLegacyRestore, visible: visible, omitted: omitted, enabled: enabled,
                       canV2: canV2, captured: captured, current: current) != expected {
                    noLegacyRestoreCaught += 1
                }
            }
        }
        #expect(multiStepCases > 0)
        #expect(unfencedCaught > 0, "Oracle must catch a mutant that drops the generation fence")
        #expect(noLegacyRestoreCaught > 0, "Oracle must catch a mutant that skips legacy health restore")
    }

    @Test func healthExtensionTwoStepWritesMatchModelOracleAcrossSeeds() async throws {
        let healthPlace = try Self.healthPlace()
        let health = SidebarNavigationCatalog.health
        let healthHome = SidebarNavigationCatalog.healthExtensionHome
        let v1: Set<String> = [NavigationSidebarVisibility.v1Feature]
        let v2: Set<String> = [NavigationSidebarVisibility.v1Feature, NavigationSidebarVisibility.v2Feature]
        let healthRaw = health.rawValue
        let homeRaw = healthHome.rawValue
        let seeds: [UInt64] = [1, 7, 42, 2026, 0xC0FFEE]

        var firstStepFailures = 0
        var secondStepFailures = 0
        var twoStepSuccesses = 0
        var hideClearedLocal = 0
        var hubSwitches = 0
        var restarts = 0
        var installs = 0
        var uninstalls = 0
        var uninstallRestartHiddenChecks = 0

        for seed in seeds {
            var rng = SplitMix64(seed: seed)
            let suffix = "\(seed)-\(UUID().uuidString)"
            let groupV2 = "health-model-v2-\(suffix)"
            let groupV1 = "health-model-v1-\(suffix)"
            defer {
                for group in [groupV2, groupV1] {
                    StateCache.remove(SidebarNavigationController.syncedCacheKey(group: group))
                    StateCache.remove(SidebarNavigationController.localEnabledCacheKey(group: group))
                }
            }
            let hubV2 = ModelHub(
                url: "https://model-v2.invalid", group: groupV2, features: v2,
                omitted: [healthRaw], enabled: [healthRaw]
            )
            let hubV1 = ModelHub(url: "https://model-v1.invalid", group: groupV1, features: v1)
            let hubs = [hubV2, hubV1]
            var oracleHubs = [
                OracleHub(supportsV2: true, omitted: [healthRaw], enabled: [healthRaw]),
                OracleHub(supportsV2: false),
            ]
            var oracleLocal: [Set<String>] = [[], []]
            var currentHub = 1
            var installed = false
            var controller = SidebarNavigationController()

            func bind(_ controller: SidebarNavigationController, hubIndex: Int) async {
                let hub = hubs[hubIndex]
                controller.bind(group: hub.group, linkID: nil, api: hub.hub.client, hasFullAccess: true)
                controller.noteHubFeatures(hub.features, authoritative: true)
                await controller.refresh()?.value
                if !oracleHubs[hubIndex].supportsV2 {
                    await Self.settleLocalCache(
                        controller, expected: oracleLocal[hubIndex], features: hub.features
                    )
                }
            }
            func checkConvergence(_ controller: SidebarNavigationController, installed: Bool, hubIndex: Int) {
                let oracle = oracleHubs[hubIndex]
                let model = hubs[hubIndex]
                #expect(model.omitted == oracle.omitted)
                #expect(model.enabled == oracle.enabled)
                #expect(model.writes == oracle.writes)
                #expect(model.attemptCount == oracle.attempts)
                #expect(controller.snapshot.sidebarOmitted
                    == Set(oracle.omitted.map { NavigationPageID(rawValue: $0) }))
                #expect(controller.snapshot.sidebarEnabled
                    == Set(oracle.enabled.map { NavigationPageID(rawValue: $0) }))
                #expect(controller.updatingEntry == nil)
                let catalog = SidebarNavigationCatalog.availablePages(
                    hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
                    hasPersonalTodos: false, hasHealth: true,
                    extensionPages: installed ? [healthPlace] : []
                )
                let enabled = oracle.supportsV2 ? oracle.enabled : oracleLocal[hubIndex]
                let expectedVisible: Bool
                if installed {
                    expectedVisible = !oracle.omitted.contains(homeRaw)
                        && !oracle.omitted.contains(healthRaw)
                        && (enabled.contains(homeRaw) || enabled.contains(healthRaw))
                } else {
                    expectedVisible = !oracle.omitted.contains(healthRaw) && enabled.contains(healthRaw)
                }
                let actualVisible = SidebarNavigationCatalog.visiblePages(
                    catalog, using: controller.confirmedArrangement,
                    sidebarOmitted: controller.snapshot.sidebarOmitted,
                    sidebarEnabled: controller.effectiveSidebarEnabled(features: hubs[hubIndex].features)
                ).contains { $0.id == health }
                #expect(actualVisible == expectedVisible,
                        "seed \(seed) installed \(installed) hub \(hubIndex)")
            }

            await bind(controller, hubIndex: currentHub)

            // Prologue: v1 local opt-in -> install -> hide (optionally first write fails) -> uninstall -> restart.
            let seedOutcome = Self.oracleToggleLegacy(
                visible: true, hub: &oracleHubs[currentHub], localEnabled: &oracleLocal[currentHub]
            )
            #expect(!seedOutcome.failed)
            _ = controller.setPageVisible(health, visible: true, features: hubs[currentHub].features)
            #expect(controller.sidebarFailure == nil)
            #expect(controller.effectiveSidebarEnabled(features: v1).contains(health))

            installed = true
            installs += 1
            if rng.bool() {
                hubs[currentHub].failAtAttempt = hubs[currentHub].attemptCount + 1
                oracleHubs[currentHub].failAtAttempt = oracleHubs[currentHub].attempts + 1
            }
            var outcome = Self.oracleToggleInstalled(
                visible: false, hub: &oracleHubs[currentHub], localEnabled: &oracleLocal[currentHub]
            )
            await controller.setPageVisible(
                health, visible: false, features: hubs[currentHub].features,
                extensionPages: [healthPlace]
            )?.value
            hubs[currentHub].failAtAttempt = nil
            oracleHubs[currentHub].failAtAttempt = nil
            #expect(controller.sidebarFailure == (outcome.failed ? .httpStatus(503) : nil))
            if outcome.firstFailed { firstStepFailures += 1 }
            if outcome.clearedLocal { hideClearedLocal += 1 }
            if outcome.failed {
                outcome = Self.oracleToggleInstalled(
                    visible: false, hub: &oracleHubs[currentHub], localEnabled: &oracleLocal[currentHub]
                )
                await controller.setPageVisible(
                    health, visible: false, features: hubs[currentHub].features,
                    extensionPages: [healthPlace]
                )?.value
                #expect(controller.sidebarFailure == nil)
                if outcome.clearedLocal { hideClearedLocal += 1 }
            }
            checkConvergence(controller, installed: installed, hubIndex: currentHub)

            installed = false
            uninstalls += 1
            await CacheWrites.drain()
            restarts += 1
            controller = SidebarNavigationController()
            await bind(controller, hubIndex: currentHub)
            checkConvergence(controller, installed: installed, hubIndex: currentHub)
            let visibleAfterUninstall = SidebarNavigationCatalog.visiblePages(
                SidebarNavigationCatalog.availablePages(
                    hasMessages: false, hasStarred: false, hasTodos: false, todosSplit: false,
                    hasPersonalTodos: false, hasHealth: true, extensionPages: []
                ),
                using: controller.confirmedArrangement,
                sidebarOmitted: controller.snapshot.sidebarOmitted,
                sidebarEnabled: controller.effectiveSidebarEnabled(features: hubs[currentHub].features)
            ).contains { $0.id == health }
            #expect(!visibleAfterUninstall, "Uninstalling after hide must not resurrect legacy Health")
            uninstallRestartHiddenChecks += 1

            for _ in 0..<36 {
                let roll = rng.int(100)
                if roll < 16 {
                    installed = true
                    installs += 1
                } else if roll < 28 {
                    installed = false
                    uninstalls += 1
                } else if roll < 40 {
                    hubSwitches += 1
                    currentHub = 1 - currentHub
                    await CacheWrites.drain()
                    await bind(controller, hubIndex: currentHub)
                } else if roll < 54 {
                    restarts += 1
                    await CacheWrites.drain()
                    controller = SidebarNavigationController()
                    await bind(controller, hubIndex: currentHub)
                } else if installed {
                    let visible = rng.bool()
                    let failMode = rng.int(4)
                    let offset = failMode == 1 ? 1 : (failMode == 2 ? 2 : 0)
                    if offset > 0 {
                        hubs[currentHub].failAtAttempt = hubs[currentHub].attemptCount + offset
                        oracleHubs[currentHub].failAtAttempt = oracleHubs[currentHub].attempts + offset
                    }
                    let outcome = Self.oracleToggleInstalled(
                        visible: visible, hub: &oracleHubs[currentHub],
                        localEnabled: &oracleLocal[currentHub]
                    )
                    await controller.setPageVisible(
                        health, visible: visible, features: hubs[currentHub].features,
                        extensionPages: [healthPlace]
                    )?.value
                    hubs[currentHub].failAtAttempt = nil
                    oracleHubs[currentHub].failAtAttempt = nil
                    #expect(controller.sidebarFailure == (outcome.failed ? .httpStatus(503) : nil),
                            "seed \(seed) visible \(visible) failMode \(failMode)")
                    if outcome.firstFailed { firstStepFailures += 1 }
                    if outcome.secondFailed { secondStepFailures += 1 }
                    if outcome.stepsAttempted >= 2 && !outcome.failed { twoStepSuccesses += 1 }
                    if outcome.clearedLocal { hideClearedLocal += 1 }
                } else if currentHub == 1 {
                    let visible = rng.bool()
                    let outcome = Self.oracleToggleLegacy(
                        visible: visible, hub: &oracleHubs[currentHub],
                        localEnabled: &oracleLocal[currentHub]
                    )
                    await controller.setPageVisible(
                        health, visible: visible, features: hubs[currentHub].features
                    )?.value
                    #expect(controller.sidebarFailure == (outcome.failed ? .httpStatus(503) : nil))
                } else {
                    hubSwitches += 1
                    currentHub = 1 - currentHub
                    await CacheWrites.drain()
                    await bind(controller, hubIndex: currentHub)
                }
                checkConvergence(controller, installed: installed, hubIndex: currentHub)
            }
        }

        #expect(firstStepFailures > 0, "Anti-vacuity: first write failure branch must be exercised")
        #expect(secondStepFailures > 0, "Anti-vacuity: second write failure branch must be exercised")
        #expect(twoStepSuccesses > 0, "Anti-vacuity: two-step success branch must be exercised")
        #expect(hideClearedLocal > 0, "Anti-vacuity: hiding must clear local health opt-in")
        #expect(hubSwitches > 0, "Anti-vacuity: hub switches must be exercised")
        #expect(restarts > 0, "Anti-vacuity: restarts must be exercised")
        #expect(installs > 0)
        #expect(uninstalls > 0)
        #expect(uninstallRestartHiddenChecks > 0)
    }

    @Test func replaysSharedSidebarDefaultHiddenFixtureThroughIOSCatalog() throws {
        struct Fixture: Decodable {
            struct CatalogEntry: Decodable { let k: String }
            struct Input: Decodable {
                let catalog: [CatalogEntry]
                let record: NavigationPreferences
            }
            struct Expected: Decodable {
                let shown: [String]
                let more: [String]
                let visible_keys: [String]
            }
            struct Case: Decodable {
                let name: String
                let input: Input
                let expected: Expected
            }
            let version: Int
            let capability: String
            let cases: [Case]
        }
        let repoRoot = URL(filePath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let data = try Data(contentsOf: repoRoot.appending(path: "spec/fixtures/navigation/sidebar-default-hidden.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        #expect(fixture.version == 1)
        #expect(fixture.capability == NavigationSidebarVisibility.v2Feature)
        #expect(fixture.cases.count >= 5)
        for tc in fixture.cases {
            let omitted = Set(tc.input.record.sidebarOmitted ?? [])
            let enabled = Set(tc.input.record.sidebarEnabled ?? [])
            let items = tc.input.catalog.map { entry in
                SidebarNavigationCatalog.PageItem(
                    id: NavigationPageID(rawValue: entry.k),
                    title: entry.k,
                    subtitle: nil,
                    symbol: Theme.Icon.inbox,
                    defaultVisible: false,
                    isExtension: entry.k.hasPrefix("p:")
                )
            }
            let arrangement = tc.input.record.pages ?? NavigationArrangement()
            let visibleIDs = SidebarNavigationCatalog.orderedCatalog(items, using: arrangement)
                .filter { SidebarNavigationCatalog.showsEntry($0.id.rawValue, omitting: omitted, enabling: enabled) }
                .map(\.id.rawValue)
            #expect(Set(visibleIDs) == Set(tc.expected.visible_keys), "\(tc.name) visible_keys")
            let projected = NavigationSidebarVisibility.projectCatalog(items.map(\.id), record: tc.input.record)
            #expect(projected.shown.map(\.rawValue) == tc.expected.shown, "\(tc.name) shown")
            #expect(projected.more.map(\.rawValue) == tc.expected.more, "\(tc.name) more")
        }
    }

    private struct SplitMix64 {
        private var state: UInt64

        init(seed: UInt64) { state = seed }

        mutating func next() -> UInt64 {
            state &+= 0x9E3779B97F4A7C15
            var z = state
            z = (z ^ (z >> 30)) &* 0xBF58476D1CE4E5B9
            z = (z ^ (z >> 27)) &* 0x94D049BB133111EB
            return z ^ (z >> 31)
        }

        mutating func int(_ upperBound: Int) -> Int {
            Int(next() % UInt64(upperBound))
        }

        mutating func bool() -> Bool { next() & 1 == 0 }
    }

    @MainActor private final class ModelHub {
        let hub: FakeHub
        let group: String
        let features: Set<String>
        var omitted: Set<String>
        var enabled: Set<String>
        var writes: [String] = []
        var attemptCount = 0
        var failAtAttempt: Int?

        init(
            url: String, group: String, features: Set<String>,
            omitted: Set<String> = [], enabled: Set<String> = []
        ) {
            hub = FakeHub(url: url)
            self.group = group
            self.features = features
            self.omitted = omitted
            self.enabled = enabled
            installRoutes()
        }

        private func installRoutes() {
            hub.on("GET", "/api/v1/navigation") { _ in
                let object: [String: Any] = [
                    "start": "home",
                    "pages": [
                        "order": ["home", "inbox", "health", "p:health/home"],
                        "shown": [],
                        "hidden": [],
                    ],
                    "sidebar_omitted": self.omitted.sorted(),
                    "sidebar_enabled": self.enabled.sorted(),
                ]
                return try! JSONSerialization.data(withJSONObject: object)
            }
            hub.on("PATCH", "/api/v1/navigation") { req in
                let fields = try JSONDecoder().decode([String: String].self, from: try #require(req.body))
                guard let op = fields["op"], let page = fields["page"] else {
                    throw APIError(status: 400, message: "Missing PATCH fields")
                }
                self.writes.append("\(op) \(page)")
                self.attemptCount += 1
                if self.failAtAttempt == self.attemptCount {
                    throw APIError(status: 503, message: "Unavailable")
                }
                switch op {
                case "omit_page":
                    self.omitted.insert(page)
                    return try JSONSerialization.data(
                        withJSONObject: ["sidebar_omitted": self.omitted.sorted()]
                    )
                case "restore_page":
                    self.omitted.remove(page)
                    return try JSONSerialization.data(
                        withJSONObject: ["sidebar_omitted": self.omitted.sorted()]
                    )
                case "enable_page":
                    self.enabled.insert(page)
                    return try JSONSerialization.data(
                        withJSONObject: ["sidebar_enabled": self.enabled.sorted()]
                    )
                case "disable_page":
                    self.enabled.remove(page)
                    return try JSONSerialization.data(
                        withJSONObject: ["sidebar_enabled": self.enabled.sorted()]
                    )
                default:
                    throw APIError(status: 400, message: "Unknown PATCH operation")
                }
            }
        }
    }

    private struct OracleHub {
        let supportsV2: Bool
        var omitted: Set<String> = []
        var enabled: Set<String> = []
        var writes: [String] = []
        var attempts = 0
        var failAtAttempt: Int?
    }

    private struct OracleOutcome {
        let failed: Bool
        let firstFailed: Bool
        let secondFailed: Bool
        let stepsAttempted: Int
        let clearedLocal: Bool
    }

    private static func oracleApply(_ op: String, _ page: String, to hub: inout OracleHub) -> Bool {
        hub.attempts += 1
        hub.writes.append("\(op) \(page)")
        if hub.failAtAttempt == hub.attempts { return false }
        switch op {
        case "omit_page": hub.omitted.insert(page)
        case "restore_page": hub.omitted.remove(page)
        case "enable_page": hub.enabled.insert(page)
        case "disable_page": hub.enabled.remove(page)
        default: break
        }
        return true
    }

    private static func oracleToggleInstalled(
        visible: Bool, hub: inout OracleHub, localEnabled: inout Set<String>
    ) -> OracleOutcome {
        let health = SidebarNavigationCatalog.health.rawValue
        let home = SidebarNavigationCatalog.healthExtensionHome.rawValue
        let first: (String, String)?
        if hub.supportsV2 {
            first = (visible ? "enable_page" : "disable_page", home)
        } else if visible {
            if hub.omitted.contains(home) {
                first = ("restore_page", home)
            } else if hub.omitted.contains(health) {
                first = ("restore_page", health)
            } else {
                first = nil
            }
        } else {
            first = ("omit_page", home)
        }
        guard let (firstOp, firstPage) = first else {
            if visible {
                localEnabled.insert(home)
            }
            return OracleOutcome(
                failed: false, firstFailed: false, secondFailed: false,
                stepsAttempted: 0, clearedLocal: false
            )
        }
        let firstSucceeded = oracleApply(firstOp, firstPage, to: &hub)
        if !firstSucceeded {
            return OracleOutcome(
                failed: true, firstFailed: true, secondFailed: false,
                stepsAttempted: 1, clearedLocal: false
            )
        }
        var clearedLocal = false
        if visible {
            if !hub.supportsV2 {
                localEnabled.insert(home)
            }
        } else {
            let removedHome = localEnabled.remove(home) != nil
            let removedHealth = localEnabled.remove(health) != nil
            clearedLocal = removedHome || removedHealth
        }
        var stepsAttempted = 1
        var attempted: Set<String> = ["\(firstOp) \(firstPage)"]
        while true {
            let next: (String, String)?
            if visible {
                if hub.omitted.contains(home) {
                    next = ("restore_page", home)
                } else if hub.omitted.contains(health) {
                    next = ("restore_page", health)
                } else {
                    next = nil
                }
            } else {
                if hub.enabled.contains(health) && hub.supportsV2 {
                    next = ("disable_page", health)
                } else if !hub.omitted.contains(home) {
                    next = ("omit_page", home)
                } else {
                    next = nil
                }
            }
            guard let (op, page) = next, attempted.insert("\(op) \(page)").inserted else { break }
            stepsAttempted += 1
            if !oracleApply(op, page, to: &hub) {
                return OracleOutcome(
                    failed: true, firstFailed: false, secondFailed: true,
                    stepsAttempted: stepsAttempted, clearedLocal: clearedLocal
                )
            }
        }
        return OracleOutcome(
            failed: false, firstFailed: false, secondFailed: false,
            stepsAttempted: stepsAttempted, clearedLocal: clearedLocal
        )
    }

    private static func oracleToggleLegacy(
        visible: Bool, hub: inout OracleHub, localEnabled: inout Set<String>
    ) -> OracleOutcome {
        let health = SidebarNavigationCatalog.health.rawValue
        if visible {
            localEnabled.insert(health)
            if hub.omitted.contains(health) {
                let ok = oracleApply("restore_page", health, to: &hub)
                return OracleOutcome(
                    failed: !ok, firstFailed: !ok, secondFailed: false,
                    stepsAttempted: 1, clearedLocal: false
                )
            }
            return OracleOutcome(
                failed: false, firstFailed: false, secondFailed: false,
                stepsAttempted: 0, clearedLocal: false
            )
        }
        localEnabled.remove(health)
        return OracleOutcome(
            failed: false, firstFailed: false, secondFailed: false,
            stepsAttempted: 0, clearedLocal: false
        )
    }

    private static func settleLocalCache(
        _ controller: SidebarNavigationController,
        expected: Set<String>,
        features: Set<String>
    ) async {
        let expectedIDs = Set(expected.map { NavigationPageID(rawValue: $0) })
        for _ in 0..<40 {
            if controller.effectiveSidebarEnabled(features: features) == expectedIDs { break }
            try? await Task.sleep(for: .milliseconds(25))
        }
        try? await Task.sleep(for: .milliseconds(40))
        #expect(controller.effectiveSidebarEnabled(features: features) == expectedIDs)
    }

    @MainActor private final class HealthHubState {
        var shown: [String]
        var hidden: [String]
        var omitted: Set<String>
        var enabled: Set<String>

        init(
            shown: [String] = [],
            hidden: [String] = [],
            omitted: Set<String> = [],
            enabled: Set<String> = []
        ) {
            self.shown = shown
            self.hidden = hidden
            self.omitted = omitted
            self.enabled = enabled
        }

        func install(on hub: FakeHub) {
            hub.on("GET", "/api/v1/navigation") { _ in self.snapshotData() }
            hub.on("PATCH", "/api/v1/navigation") { req in try self.patch(req) }
            hub.on("PUT", "/api/v1/navigation") { req in try self.put(req) }
        }

        private func snapshotData() -> Data {
            let object: [String: Any] = [
                "start": "home",
                "pages": [
                    "order": ["home", "inbox", "health", "p:health/home"],
                    "shown": shown,
                    "hidden": hidden,
                ],
                "sidebar_omitted": omitted.sorted(),
                "sidebar_enabled": enabled.sorted(),
            ]
            return try! JSONSerialization.data(withJSONObject: object)
        }

        func patch(_ req: LocalRequest) throws -> Data {
            let fields = try JSONDecoder().decode([String: String].self, from: try #require(req.body))
            guard let op = fields["op"], let page = fields["page"] else {
                throw APIError(status: 400, message: "Missing PATCH fields")
            }
            switch op {
            case "omit_page":
                omitted.insert(page)
                return try! JSONSerialization.data(withJSONObject: ["sidebar_omitted": omitted.sorted()])
            case "restore_page":
                omitted.remove(page)
                return try! JSONSerialization.data(withJSONObject: ["sidebar_omitted": omitted.sorted()])
            case "enable_page":
                enabled.insert(page)
                return try! JSONSerialization.data(withJSONObject: ["sidebar_enabled": enabled.sorted()])
            case "disable_page":
                enabled.remove(page)
                return try! JSONSerialization.data(withJSONObject: ["sidebar_enabled": enabled.sorted()])
            default:
                throw APIError(status: 400, message: "Unknown PATCH operation")
            }
        }

        func put(_ req: LocalRequest) throws -> Data {
            let requestBody = try #require(req.body)
            let object = try #require(
                JSONSerialization.jsonObject(with: requestBody) as? [String: Any]
            )
            if let next = object["sidebar_enabled"] as? [String] { enabled = Set(next) }
            if let next = object["sidebar_omitted"] as? [String] { omitted = Set(next) }
            let data: [String: Any] = [
                "sidebar_enabled": enabled.sorted(),
                "sidebar_omitted": omitted.sorted(),
            ]
            return try! JSONSerialization.data(withJSONObject: data)
        }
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
