import Foundation
import Testing
import PersonaNavigationSchedules

private let inbox = NavigationPageID(rawValue: "inbox")
private let todos = NavigationPageID(rawValue: "todos")
private let routines = NavigationPageID(rawValue: "routines")
private let extensionPage = NavigationPageID(rawValue: "p:future-extension/board")
private let futurePage = NavigationPageID(rawValue: "future-page")

private func reply(_ json: String, status: Int = 200) -> NavigationClient.Response {
    .init(status: status, body: Data(json.utf8))
}

private func event(_ json: String) throws -> NavigationEvent {
    try JSONDecoder().decode(NavigationEvent.self, from: Data(json.utf8))
}

private actor NavigationHub {
    private var pages = Data(#"{"order":["inbox","p:future-extension/board","todos","future-page"],"shown":["future-page","todos"],"hidden":["p:future-extension/board","future-page"],"more":false,"groups":[{"id":""},{"id":"u:bookmarks","title":"Bookmarks"}],"assign":{"future-page":"u:bookmarks"},"removed":["old-group"]}"#.utf8)

    func respond(to request: NavigationClient.Request) throws -> NavigationClient.Response {
        #expect(request.path == "/api/v1/navigation")
        switch request.method {
        case .get:
            #expect(request.body == nil)
        case .patch: Issue.record("An arrangement save must not edit sidebar omissions")
        case .put:
            let data = try JSONEncoder().encode(#require(request.body))
            let object = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
            #expect(Set(object.keys) == ["pages"])
            pages = try JSONSerialization.data(withJSONObject: #require(object["pages"]))
        }
        return reply("""
        {"start":"home","overview":[{"section":"needs_you"}],"pages":\(String(decoding: pages, as: UTF8.self))}
        """)
    }
}

@Test func editRoundTripsThroughPagesOnlyAndPreservesUnknownIDsAndPlacement() async throws {
    let hub = NavigationHub()
    let client = NavigationClient { try await hub.respond(to: $0) }
    let store = NavigationStore(client: client)
    await store.refresh()
    let read = await store.state
    #expect(read.access == .editable)
    #expect(read.arrangement.order == [inbox, extensionPage, todos, futurePage])
    #expect(read.arrangement.orderedPages([routines, todos, inbox]) == [inbox, routines, todos])
    #expect(read.arrangement.visibility(of: futurePage) == .hidden)

    await store.apply(.reorder([todos, inbox]))
    await store.apply(.setVisibility(todos, .hidden))
    await store.apply(.setVisibility(inbox, .shown))
    let draft = await store.state
    #expect(draft.confirmedArrangement == read.arrangement)
    #expect(draft.arrangement.order == [todos, extensionPage, inbox, futurePage])
    #expect(draft.arrangement.shown == [futurePage, inbox])
    #expect(draft.arrangement.hidden == [extensionPage, futurePage, todos])
    #expect(draft.arrangement.more == false)
    #expect(draft.arrangement.groups == [.init(id: ""), .init(id: "u:bookmarks", title: "Bookmarks")])
    #expect(draft.arrangement.assign == ["future-page": "u:bookmarks"])
    #expect(draft.arrangement.removed == ["old-group"])

    await store.save()
    #expect(await store.state.confirmedArrangement == draft.arrangement)
    #expect(await store.state.hasDraft == false)
    #expect(try await client.read() == .arrangement(draft.arrangement))
}

@Test func handlesUnsetExplicitEmptyAndGoNilLists() async throws {
    let unset = NavigationClient { _ in reply(#"{"start":"", "overview":[]}"#) }
    let empty = NavigationClient { _ in reply(#"{"pages":{"order":[],"shown":[],"hidden":[]}}"#) }
    let nilLists = NavigationClient { _ in reply(#"{"pages":{"order":null,"shown":null,"hidden":["future-page"]}}"#) }
    #expect(try await unset.read() == .arrangement(nil))
    #expect(try await empty.read() == .arrangement(.init()))
    #expect(try await nilLists.read() == .arrangement(.init(hidden: [futurePage])))
}

@Test func copiesLegacyHiddenChoicesAndBlocksEdits() async {
    let store = NavigationStore(client: NavigationClient { request in
        #expect(request.method == .get)
        return reply(#"{"pages":{"hidden":["inbox","future-page"]}}"#)
    })
    await store.refresh()
    await store.apply(.setVisibility(inbox, .shown))
    await store.save()

    let state = await store.state
    #expect(state.access == .visibilityOnly)
    #expect(state.arrangement == .init(hidden: [inbox, futurePage]))
    #expect(!state.hasDraft)
}

@Test(arguments: [404, 405])
func oldRoutesFallBackOnReadAndPreserveDraftOnWrite(status: Int) async {
    let old = NavigationStore(client: NavigationClient { _ in .init(status: status) })
    await old.refresh()
    #expect(await old.state.access == .unavailable)
    #expect(await old.state.arrangement == .init())

    let readOnly = NavigationStore(client: NavigationClient { request in
        switch request.method {
        case .get: reply(#"{"pages":{"order":["todos","inbox"],"shown":[],"hidden":[]}}"#)
        case .put, .patch: .init(status: status)
        }
    })
    await readOnly.refresh()
    await readOnly.apply(.setVisibility(inbox, .hidden))
    await readOnly.save()
    await readOnly.refresh()

    let state = await readOnly.state
    #expect(state.access == .readOnly)
    #expect(state.confirmedArrangement.order == [todos, inbox])
    #expect(state.confirmedArrangement.visibility(of: inbox) == .automatic)
    #expect(state.arrangement.visibility(of: inbox) == .hidden)
    #expect(state.hasDraft)
    await readOnly.discardDraft()
    #expect(await readOnly.state.arrangement.visibility(of: inbox) == .automatic)
}

@Test(arguments: [reply("{}"), .init(status: 204), reply(#"{"pages":{"hidden":["todos"]}}"#)])
func oldWriteResponsesDoNotAcknowledgeFullArrangement(response: NavigationClient.Response) async {
    let store = NavigationStore(client: NavigationClient { request in
        request.method == .get ? reply(#"{"sidebar_omitted":["inbox"]}"#) : response
    })
    await store.refresh()
    await store.apply(.reorder([todos, inbox]))
    await store.save()

    let state = await store.state
    #expect(state.sidebarOmitted == [inbox])
    #expect(state.access == .readOnly || state.access == .visibilityOnly)
    #expect(state.confirmedArrangement.order.isEmpty)
    #expect(state.arrangement.order == [todos, inbox])
    #expect(state.hasDraft)
}

@Test(arguments: [403, 503])
func failedSaveRemainsRetryable(status: Int) async {
    let hub = ControlledNavigationHub()
    let store = NavigationStore(client: NavigationClient { await hub.respond(to: $0) })
    await refresh(store, from: hub, with: reply("{}"))

    await store.apply(.setVisibility(inbox, .hidden))
    let first = Task { await store.save() }
    await hub.next().finish(.init(status: status))
    await first.value
    let failed = await store.state
    #expect(failed.access == .editable)
    #expect(failed.saveFailure == .httpStatus(status))
    #expect(failed.hasDraft)
    #expect(failed.confirmedArrangement.hidden.isEmpty)

    let retry = Task { await store.save() }
    let request = await hub.next()
    #expect(request.request.method == .put)
    request.finish(reply(#"{"pages":{"order":[],"shown":[],"hidden":["inbox"]}}"#))
    await retry.value
    #expect(await store.state.saveFailure == nil)
    #expect(await store.state.confirmedArrangement.hidden == [inbox])
    #expect(await store.state.hasDraft == false)
}

@Test func aFailedReadKeepsConfirmedVisibilityAndReportsInvalidResponses() async {
    let hub = ControlledNavigationHub()
    let store = NavigationStore(client: NavigationClient { await hub.respond(to: $0) })
    await refresh(store, from: hub, with: reply(#"{"pages":{"order":[],"shown":[],"hidden":["inbox"]}}"#))
    await refresh(store, from: hub, with: reply(#"{"pages":{"hidden":"not a list"}}"#))
    let state = await store.state
    #expect(state.access == .editable)
    #expect(state.confirmedArrangement.hidden == [inbox])
    #expect(state.refreshFailure == .invalidResponse)
}

@Test func outOfOrderReadsAndWebSocketEventsRefreshOnlyPages() async throws {
    let hub = ControlledNavigationHub()
    let store = NavigationStore(client: NavigationClient { await hub.respond(to: $0) })
    await store.receive(try event(#"{"type":"navigation","start":"home","overview":[]}"#))

    let older = Task { await store.refresh() }
    let slowRequest = await hub.next()
    let pages = try event(#"{"type":"navigation","pages":{"hidden":["todos"]}}"#)
    let newer = Task { await store.receive(pages) }
    let fastRequest = await hub.next()
    #expect(slowRequest.request.method == .get)
    #expect(fastRequest.request.method == .get)
    fastRequest.finish(reply(#"{"pages":{"order":["inbox","todos"],"shown":[],"hidden":[]}}"#))
    await newer.value
    slowRequest.finish(reply(#"{"pages":{"order":["todos","inbox"],"shown":[],"hidden":["inbox"]}}"#))
    await older.value

    let state = await store.state
    #expect(state.arrangement.order == [inbox, todos])
    #expect(state.arrangement.hidden.isEmpty)
    #expect(!state.isRefreshing)
}

@Test func serializesWritesFencesReadsAndRebasesEditsOverRemoteChanges() async throws {
    let hub = ControlledNavigationHub()
    let store = NavigationStore(client: NavigationClient { await hub.respond(to: $0) })
    await refresh(store, from: hub, with: reply(#"{"pages":{"order":["inbox","todos"],"shown":[],"hidden":[]}}"#))

    let staleRead = Task { await store.refresh() }
    let staleRequest = await hub.next()
    await store.apply(.reorder([todos, inbox]))
    let save = Task { await store.save() }
    let write = await hub.next()
    #expect(write.request.method == .put)
    #expect(await store.state.isSaving)

    await store.apply(.setVisibility(inbox, .hidden))
    await store.save()
    await store.receive(try event(#"{"type":"navigation","pages":{}}"#))
    write.finish(reply(#"{"pages":{"order":["todos","inbox"],"shown":[],"hidden":[]}}"#))
    let pulledAfterSave = await hub.next()
    #expect(pulledAfterSave.request.method == .get)
    pulledAfterSave.finish(reply(#"{"pages":{"order":["todos","future-page","inbox"],"shown":[],"hidden":["future-page"]}}"#))
    await save.value
    staleRequest.finish(reply(#"{"pages":{"order":["inbox","todos"],"shown":[],"hidden":[]}}"#))
    await staleRead.value

    let state = await store.state
    #expect(state.confirmedArrangement.order == [todos, futurePage, inbox])
    #expect(state.confirmedArrangement.hidden == [futurePage])
    #expect(state.arrangement.hidden == [futurePage, inbox])
    #expect(state.hasDraft)
    #expect(!state.isSaving)
}

private func refresh(
    _ store: NavigationStore, from hub: ControlledNavigationHub, with response: NavigationClient.Response
) async {
    let read = Task { await store.refresh() }
    let request = await hub.next()
    #expect(request.request.method == .get)
    request.finish(response)
    await read.value
}

private actor ControlledNavigationHub {
    struct Exchange: Sendable {
        let request: NavigationClient.Request
        let continuation: CheckedContinuation<NavigationClient.Response, Never>

        func finish(_ response: NavigationClient.Response) { continuation.resume(returning: response) }
    }

    private var pending: [Exchange] = []
    private var consumer: CheckedContinuation<Exchange, Never>?

    func respond(to request: NavigationClient.Request) async -> NavigationClient.Response {
        await withCheckedContinuation { continuation in
            let exchange = Exchange(request: request, continuation: continuation)
            if let consumer {
                self.consumer = nil
                consumer.resume(returning: exchange)
            } else {
                pending.append(exchange)
            }
        }
    }

    func next() async -> Exchange {
        if !pending.isEmpty { return pending.removeFirst() }
        return await withCheckedContinuation { consumer = $0 }
    }
}

// #24252: a page switched off (its module or Labs page off, its extension disabled) is not in the editor's list; reordering
// the others keeps its saved place, so it comes back where the user put it, as the web keeps it (`keepAbsent`).
@Test func reorderKeepsASwitchedOffPageInItsPlaceAndNewPagesAtTheirDefault() {
    let health = NavigationPageID(rawValue: "health")
    let knowledge = NavigationPageID(rawValue: "kb")
    let saved = NavigationArrangement(order: [inbox, health, todos, routines, knowledge])
    // Health is off; Knowledge is moved above To-dos
    let moved = saved.applying(.reorder([inbox, knowledge, todos, routines]))
    #expect(moved.order == [inbox, health, knowledge, todos, routines])
    // Health on again: right after the Inbox, where it was
    #expect(moved.orderedPages([inbox, health, todos, routines, knowledge]) == [inbox, health, knowledge, todos, routines])
    // a page that appears for the first time goes where it would by default (here, last)
    #expect(moved.orderedPages([inbox, health, todos, routines, knowledge, extensionPage]) == [inbox, health, knowledge, todos, routines, extensionPage])
}

@Test func resetForgetsTheWholeArrangementAsTheWebDoes() throws {
    let arranged = NavigationArrangement(
        order: [todos, inbox], shown: [routines], hidden: [todos], more: false,
        groups: [.init(id: "u:life", title: "Life")], assign: ["todos": "u:life"], removed: ["old-group"]
    )
    #expect(!arranged.isDefault)
    let reset = arranged.applying(.reset)
    #expect(reset.isDefault)
    #expect(reset == NavigationArrangement())
    let object = try #require(JSONSerialization.jsonObject(with: JSONEncoder().encode(reset)) as? [String: Any])
    #expect(Set(object.keys) == ["order", "shown", "hidden"])
}

@Test func editingPagesRoundTripsIndependentSidebarAndUnknownFields() throws {
    let data = Data(#"""
    {
      "pages":{"order":["todos"],"shown":["inbox"],"hidden":["todos"],"future_page":{"v":2},
               "groups":[{"id":"work","icon":"new"}],"assign":{"inbox":"work"}},
      "sidebar_omitted":[" inbox ","inbox","","settings"," settings ","future-page","p:Team/Notes"],
      "sidebar_enabled":[" knowledge ","kb","schedules","token_usage","settings","extension:Team/Board"],
      "tabs":["inbox"],"future":{"flags":[true,null,1.5]}
    }
    """#.utf8)
    var preferences = try JSONDecoder().decode(NavigationPreferences.self, from: data)
    #expect(preferences.sidebarOmitted?.map(\.rawValue) == ["inbox", "settings", "future-page", "p:Team/Notes"])
    #expect(preferences.sidebarEnabled?.map(\.rawValue) == ["kb", "routines", "machines", "settings", "p:Team/Board"])
    #expect(preferences.pages?.visibility(of: inbox) == .shown)
    preferences.pages = preferences.pages?.applying(.setVisibility(todos, .automatic))
    let encoded = try JSONEncoder().encode(preferences)
    let object = try #require(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
    let pages = try #require(object["pages"] as? [String: Any])
    #expect(object["sidebar_omitted"] as? [String] == ["inbox", "settings", "future-page", "p:Team/Notes"])
    #expect(object["sidebar_enabled"] as? [String] == ["kb", "routines", "machines", "settings", "p:Team/Board"])
    #expect(object["tabs"] as? [String] == ["inbox"])
    #expect((object["future"] as? NSDictionary) == ["flags": [true, NSNull(), 1.5] as [Any]])
    #expect(pages["hidden"] as? [String] == [])
    #expect(pages["sidebar_omitted"] == nil)
    #expect(pages["sidebar_enabled"] == nil)
    #expect(pages["future_page"] as? [String: Int] == ["v": 2])
    #expect((pages["groups"] as? [[String: String]])?.first?["icon"] == "new")
    #expect(try JSONDecoder().decode(NavigationPreferences.self, from: encoded).pages == preferences.pages)
}

@Test func sidebarOmissionsNormalizeAliasesWithoutRewritingLegacyVisibility() throws {
    let data = Data(#"""
    {"sidebar_omitted":["knowledge","kb","schedules","token_usage","machines","extension:demo/card"],"sidebar_enabled":["knowledge","schedules","settings"],"pages":{"hidden":["schedules"]}}
    """#.utf8)
    let saved = try JSONDecoder().decode(NavigationPreferences.self, from: data)
    #expect(saved.sidebarOmitted?.map(\.rawValue) == ["kb", "routines", "machines", "p:demo/card"])
    #expect(saved.sidebarEnabled?.map(\.rawValue) == ["kb", "routines", "settings"])
    #expect(saved.pages?.visibility(of: routines) == .automatic)
}

@Test func sidebarOmissionsAndEnabledSurvivePagesOnlySaveAndRefreshOnIndependentEvents() async throws {
    let hub = ControlledNavigationHub()
    let store = NavigationStore(client: NavigationClient { await hub.respond(to: $0) })
    await refresh(store, from: hub, with: reply(#"{"sidebar_omitted":["settings","inbox"],"sidebar_enabled":["kb","todos"],"future":true}"#))
    #expect(await store.state.sidebarOmitted == [NavigationPageID(rawValue: "settings"), inbox])
    #expect(await store.state.sidebarEnabled == [NavigationPageID(rawValue: "kb"), todos])
    #expect(await store.state.arrangement.isDefault)
    await store.apply(.setVisibility(inbox, .shown))
    let save = Task { await store.save() }
    let write = await hub.next()
    let body = try JSONEncoder().encode(#require(write.request.body))
    let fields = try #require(JSONSerialization.jsonObject(with: body) as? [String: Any])
    #expect(Set(fields.keys) == ["pages"], "Do not overwrite newer choices made on another device")
    write.finish(.init(status: 200, body: body))
    await save.value
    #expect(await store.state.sidebarOmitted == [NavigationPageID(rawValue: "settings"), inbox])
    #expect(await store.state.sidebarEnabled == [NavigationPageID(rawValue: "kb"), todos])
    #expect(await store.state.confirmedArrangement.shown == [inbox])

    let cleared = try event(#"{"type":"navigation","sidebar_omitted":[]}"#)
    try #require(cleared.invalidatesPages && !cleared.invalidatesTabs)
    let refreshOmitted = Task { await store.receive(cleared) }
    await hub.next().finish(reply(#"{"pages":{"hidden":["todos"]},"sidebar_omitted":[],"sidebar_enabled":["kb"]}"#))
    await refreshOmitted.value
    #expect(await store.state.sidebarOmitted.isEmpty)
    #expect(await store.state.sidebarEnabled == [NavigationPageID(rawValue: "kb")])
    #expect(await store.state.access == .visibilityOnly)
    #expect(await store.state.confirmedArrangement.hidden == [todos])

    let enabledEvent = try event(#"{"type":"navigation","sidebar_enabled":["settings"]}"#)
    try #require(enabledEvent.invalidatesPages && !enabledEvent.invalidatesTabs)
    let refreshEnabled = Task { await store.receive(enabledEvent) }
    await hub.next().finish(reply(#"{"pages":{"order":[],"shown":[],"hidden":[]},"sidebar_enabled":["settings"]}"#))
    await refreshEnabled.value
    #expect(await store.state.sidebarEnabled == [NavigationPageID(rawValue: "settings")])
}

@Test func sidebarPatchesChangeOnlyTargetedFieldAndAllowSettingsAndRestoreOmitted() async throws {
    let hub = ControlledNavigationHub()
    let store = NavigationStore(client: NavigationClient { await hub.respond(to: $0) })
    await refresh(store, from: hub, with: reply(#"{"pages":{"order":["inbox","todos"],"hidden":["todos"]},"sidebar_omitted":["inbox"]}"#))
    await store.apply(.reorder([todos, inbox]))
    let before = await store.state
    for op in [NavigationClient.SidebarUpdate.Operation.omit, .restore] {
        let edit = try #require(NavigationClient.SidebarUpdate(op, page: extensionPage))
        let patch = Task { await store.updateSidebar(edit) }
        let write = await hub.next()
        #expect(write.request.method.rawValue == "PATCH")
        #expect(write.request.path == "/api/v1/navigation")
        #expect(write.request.body == nil && write.request.tabs == nil && write.request.sidebarVisibility == nil)
        let data = try JSONEncoder().encode(#require(write.request.sidebar))
        let fields = try JSONDecoder().decode([String: String].self, from: data)
        #expect(fields == ["op": op == .omit ? "omit_page" : "restore_page", "page": extensionPage.rawValue])
        #expect(await store.state.isSaving)
        await store.save()
        write.finish(reply(op == .omit ? #"{"sidebar_omitted":["inbox","p:future-extension/board"]}"# : #"{"sidebar_omitted":["inbox"]}"#))
        #expect(await patch.value == nil)
        let after = await store.state
        #expect(after.sidebarOmitted == (op == .omit ? [inbox, extensionPage] : [inbox]))
        #expect(after.confirmedArrangement == before.confirmedArrangement)
        #expect(after.hasDraft && after.arrangement == before.arrangement && !after.isSaving)
    }

    // Settings is now an ordinary page key on both omit/restore and enable/disable.
    let enableSettings = try #require(NavigationClient.SidebarUpdate(.enable, page: .init(rawValue: " settings ")))
    #expect(enableSettings.page == NavigationPageID(rawValue: "settings"))
    let enableSettingsTask = Task { await store.updateSidebar(enableSettings) }
    let enableWrite = await hub.next()
    #expect(enableWrite.request.method == .patch)
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(enableWrite.request.sidebar)))
            == ["op": "enable_page", "page": "settings"])
    enableWrite.finish(reply(#"{"sidebar_enabled":["settings"]}"#))
    #expect(await enableSettingsTask.value == nil)
    #expect(await store.state.sidebarEnabled == [NavigationPageID(rawValue: "settings")])

    // Enabling a built-in page that is also in sidebar_omitted sends enable_page followed by restore_page.
    let enableInbox = try #require(NavigationClient.SidebarUpdate(.enable, page: inbox))
    let enableInboxTask = Task { await store.updateSidebar(enableInbox) }
    let enableInboxWrite = await hub.next()
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(enableInboxWrite.request.sidebar)))
            == ["op": "enable_page", "page": "inbox"])
    enableInboxWrite.finish(reply(#"{"sidebar_enabled":["settings","inbox"]}"#))
    let restoreInboxWrite = await hub.next()
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(restoreInboxWrite.request.sidebar)))
            == ["op": "restore_page", "page": "inbox"])
    restoreInboxWrite.finish(reply(#"{"sidebar_omitted":[]}"#))
    #expect(await enableInboxTask.value == nil)
    #expect(await store.state.sidebarEnabled == [NavigationPageID(rawValue: "settings"), inbox])
    #expect(await store.state.sidebarOmitted.isEmpty)

    // Disabling a built-in page sends disable_page and leaves pages draft intact.
    let disableInbox = try #require(NavigationClient.SidebarUpdate(.disable, page: inbox))
    let disableTask = Task { await store.updateSidebar(disableInbox) }
    let disableWrite = await hub.next()
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(disableWrite.request.sidebar)))
            == ["op": "disable_page", "page": "inbox"])
    disableWrite.finish(reply(#"{"sidebar_enabled":["settings"]}"#))
    #expect(await disableTask.value == nil)
    let afterDisable = await store.state
    #expect(afterDisable.sidebarEnabled == [NavigationPageID(rawValue: "settings")])
    #expect(afterDisable.hasDraft && afterDisable.arrangement == before.arrangement)

    // Extension pages use the exact same enable_page (+ restore_page if omitted) / disable_page flow.
    let omitExt = try #require(NavigationClient.SidebarUpdate(.omit, page: extensionPage))
    let omitExtTask = Task { await store.updateSidebar(omitExt) }
    await hub.next().finish(reply(#"{"sidebar_omitted":["p:future-extension/board"]}"#))
    #expect(await omitExtTask.value == nil)
    let enableExt = try #require(NavigationClient.SidebarUpdate(.enable, page: extensionPage))
    let enableExtTask = Task { await store.updateSidebar(enableExt) }
    let enableExtWrite = await hub.next()
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(enableExtWrite.request.sidebar)))
            == ["op": "enable_page", "page": extensionPage.rawValue])
    enableExtWrite.finish(reply(#"{"sidebar_enabled":["settings","p:future-extension/board"]}"#))
    let restoreExtWrite = await hub.next()
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(restoreExtWrite.request.sidebar)))
            == ["op": "restore_page", "page": extensionPage.rawValue])
    restoreExtWrite.finish(reply(#"{"sidebar_omitted":[]}"#))
    #expect(await enableExtTask.value == nil)
    #expect(await store.state.sidebarEnabled == [NavigationPageID(rawValue: "settings"), extensionPage])
    #expect(await store.state.sidebarOmitted.isEmpty)

    let disableExt = try #require(NavigationClient.SidebarUpdate(.disable, page: extensionPage))
    let disableExtTask = Task { await store.updateSidebar(disableExt) }
    let disableExtWrite = await hub.next()
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(disableExtWrite.request.sidebar)))
            == ["op": "disable_page", "page": extensionPage.rawValue])
    disableExtWrite.finish(reply(#"{"sidebar_enabled":["settings"]}"#))
    let omitExtWrite = await hub.next()
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(omitExtWrite.request.sidebar)))
            == ["op": "omit_page", "page": extensionPage.rawValue])
    omitExtWrite.finish(reply(#"{"sidebar_omitted":["p:future-extension/board"]}"#))
    #expect(await disableExtTask.value == nil)
    #expect(await store.state.sidebarEnabled == [NavigationPageID(rawValue: "settings")])
    #expect(await store.state.sidebarOmitted == [extensionPage])

    // Reset to defaults PUTs {"sidebar_enabled": [], "sidebar_omitted": []} without touching pages.
    let resetTask = Task { await store.updateSidebarVisibility(.resetDefaults) }
    let resetWrite = await hub.next()
    #expect(resetWrite.request.method == .put)
    #expect(resetWrite.request.body == nil && resetWrite.request.tabs == nil && resetWrite.request.sidebar == nil)
    let resetData = try JSONEncoder().encode(#require(resetWrite.request.sidebarVisibility))
    let resetFields = try #require(JSONSerialization.jsonObject(with: resetData) as? [String: Any])
    #expect(Set(resetFields.keys) == ["sidebar_enabled", "sidebar_omitted"])
    #expect(resetFields["sidebar_enabled"] as? [String] == [])
    #expect(resetFields["sidebar_omitted"] as? [String] == [])
    resetWrite.finish(reply(#"{"sidebar_enabled":[],"sidebar_omitted":[]}"#))
    #expect(await resetTask.value == nil)
    let afterReset = await store.state
    #expect(afterReset.sidebarEnabled.isEmpty)
    #expect(afterReset.sidebarOmitted.isEmpty)
    #expect(afterReset.hasDraft && afterReset.arrangement == before.arrangement)
}

@Test func replaysSharedSidebarDefaultHiddenFixture() throws {
    struct Fixture: Decodable {
        struct CatalogGroup: Decodable { let id: String }
        struct CatalogEntry: Decodable {
            let k: String
            let group: CatalogGroup?
        }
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
        .deletingLastPathComponent() // PersonaNavigationSchedulesTests
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // PersonaNavigationSchedules
        .deletingLastPathComponent() // Packages
        .deletingLastPathComponent() // apple
        .deletingLastPathComponent() // repo root
    let url = repoRoot.appending(path: "spec/fixtures/navigation/sidebar-default-hidden.json")
    let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    #expect(fixture.version == 1)
    #expect(fixture.capability == NavigationSidebarVisibility.v2Feature)
    #expect(fixture.cases.count >= 5)
    for tc in fixture.cases {
        let catalog = tc.input.catalog.map { NavigationPageID(rawValue: $0.k) }
        let grouped = Set(tc.input.catalog.compactMap { $0.group != nil ? NavigationPageID(rawValue: $0.k) : nil })
        let projected = NavigationSidebarVisibility.projectCatalog(catalog, record: tc.input.record, groupedPages: grouped)
        #expect(projected.shown.map(\.rawValue) == tc.expected.shown, "\(tc.name) shown")
        #expect(projected.more.map(\.rawValue) == tc.expected.more, "\(tc.name) more")
        #expect(projected.visibleKeys.map(\.rawValue) == tc.expected.visible_keys, "\(tc.name) visible_keys")
    }
}

@Test func replaysSharedUIPlacementsBehaviorSidebarFixture() throws {
    struct BehaviorFixture: Decodable {
        struct Sidebar: Decodable {
            let initial: NavigationPreferences
            let settings_omittable: Bool
            let legacy: NavigationPreferences
            let expected: NavigationPreferences
            let shown: [String]
            let more: [String]
        }
        let sidebar: Sidebar
    }
    let repoRoot = URL(filePath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
    let url = repoRoot.appending(path: "spec/fixtures/ui-placements/behavior.json")
    let fixture = try JSONDecoder().decode(BehaviorFixture.self, from: Data(contentsOf: url))
    let sample = fixture.sidebar
    #expect(sample.settings_omittable == true)
    #expect(NavigationClient.SidebarUpdate(.omit, page: NavigationPageID(rawValue: "settings")) != nil)
    #expect(NavigationClient.SidebarUpdate(.enable, page: NavigationPageID(rawValue: "settings")) != nil)
    #expect(sample.expected.sidebarEnabled?.map(\.rawValue) == ["home", "kb", "settings"])
    #expect(sample.expected.sidebarOmitted?.map(\.rawValue) == ["inbox"])
    let catalog = ["home", "inbox", "kb", "settings"].map(NavigationPageID.init(rawValue:))
    let projected = NavigationSidebarVisibility.projectCatalog(catalog, record: sample.expected)
    #expect(projected.shown.map(\.rawValue) == sample.shown)
    #expect(projected.more.map(\.rawValue) == sample.more)
}

@Test func extensionPagesDefaultHiddenAndOmittedWinsOverEnabled() {
    let markets = NavigationPageID(rawValue: "p:markets/watchlist")
    let weeklyReview = NavigationPageID(rawValue: "p:weekly-review/reviews")
    let healthHome = NavigationPageID(rawValue: "p:health/home")

    #expect(!NavigationSidebarVisibility.isPageVisible(markets, enabled: [], omitted: []))
    #expect(!NavigationSidebarVisibility.isPageVisible(weeklyReview, enabled: [], omitted: []))
    #expect(!NavigationSidebarVisibility.isPageVisible(healthHome, enabled: [], omitted: []))
    #expect(!NavigationSidebarVisibility.isPageVisible("extension:markets/watchlist", enabled: [], omitted: []))

    #expect(NavigationSidebarVisibility.isPageVisible(markets, enabled: [markets], omitted: []))
    #expect(NavigationSidebarVisibility.isPageVisible("extension:markets/watchlist", enabled: [markets], omitted: []))
    #expect(!NavigationSidebarVisibility.isPageVisible(weeklyReview, enabled: [markets], omitted: []))

    #expect(!NavigationSidebarVisibility.isPageVisible(markets, enabled: [markets], omitted: [markets]))
    #expect(!NavigationSidebarVisibility.isPageVisible("extension:markets/watchlist", enabled: [markets], omitted: [markets]))

    // Opted-in ungrouped extension page with empty pages.shown/hidden lands in `more`,
    // while an opted-in grouped extension page defaults to `shown`.
    let notes = NavigationPageID(rawValue: "p:notes/index")
    let defaultPlacement = NavigationSidebarVisibility.projectCatalog(
        [notes, markets],
        record: NavigationPreferences(sidebarEnabled: [notes, markets]),
        groupedPages: [notes]
    )
    #expect(defaultPlacement.shown == [notes])
    #expect(defaultPlacement.more == [markets])
    #expect(defaultPlacement.visibleKeys == [notes, markets])
}

@Test func sidebarFailureKeepsTheLastReceiptAndAConcurrentEventRefreshesAfterRetry() async throws {
    let hub = ControlledNavigationHub()
    let store = NavigationStore(client: NavigationClient { await hub.respond(to: $0) })
    await refresh(store, from: hub, with: reply(#"{"pages":{"hidden":["todos"]},"sidebar_omitted":["inbox"]}"#))
    let edit = try #require(NavigationClient.SidebarUpdate(.restore, page: inbox))
    for response in [reply("{}", status: 405), reply("{}"), reply(#"{"sidebar_omitted":["inbox"]}"#)] {
        let patch = Task { await store.updateSidebar(edit) }
        await hub.next().finish(response)
        #expect(await patch.value == (response.status == 405 ? .httpStatus(405) : .invalidResponse))
        #expect(await store.state.sidebarOmitted == [inbox])
        #expect(await !store.state.isSaving)
    }
    let retry = Task { await store.updateSidebar(edit) }
    let write = await hub.next()
    await store.receive(try event(#"{"type":"navigation","sidebar_omitted":["routines"]}"#))
    write.finish(reply(#"{"sidebar_omitted":[]}"#))
    let refresh = await hub.next()
    #expect(refresh.request.method == .get)
    refresh.finish(reply(#"{"pages":{"hidden":["todos"]},"sidebar_omitted":["routines"]}"#))
    #expect(await retry.value == nil)
    #expect(await store.state.sidebarOmitted == [routines])
    #expect(await store.state.access == .visibilityOnly)
}

@Test func disablingExtensionPageOnV1V2HubMirrorsOmitPageForOlderClients() async throws {
    let markets = NavigationPageID(rawValue: "p:markets/watchlist")
    let hub = ControlledNavigationHub()
    let store = NavigationStore(client: NavigationClient { await hub.respond(to: $0) })
    await refresh(store, from: hub, with: reply(#"{"sidebar_enabled":["p:markets/watchlist"],"sidebar_omitted":[]}"#))
    let disable = try #require(NavigationClient.SidebarUpdate(.disable, page: markets))
    let task = Task { await store.updateSidebar(disable, restoreIfOmitted: true) }
    let first = await hub.next()
    #expect(first.request.method == .patch)
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(first.request.sidebar))) == ["op": "disable_page", "page": "p:markets/watchlist"])
    first.finish(reply(#"{"sidebar_enabled":[]}"#))
    let mirror = await hub.next()
    #expect(mirror.request.method == .patch)
    #expect(try JSONDecoder().decode([String: String].self, from: JSONEncoder().encode(#require(mirror.request.sidebar))) == ["op": "omit_page", "page": "p:markets/watchlist"])
    mirror.finish(reply(#"{"sidebar_omitted":["p:markets/watchlist"]}"#))
    #expect(await task.value == nil)
    #expect(await store.state.sidebarEnabled.isEmpty)
    #expect(await store.state.sidebarOmitted == [markets])
}
