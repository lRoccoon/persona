import Foundation
import Testing
@testable import Persona
import PersonaWire

@MainActor struct SessionListTests {
    private func row(_ n: Int, text: String = "") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"demo","session_id":"s\#(n)","title":"Agent \#(n)","last_text":"\#(text)","state":"working","waiting":false}"#.utf8))
    }
    private func counts(_ total: Int = 8000) -> SessionListCounts {
        SessionListCounts(total: total, machine: ["demo": total], project: [:], group: [:], state: ["working": total], revision: "r1")
    }
    private func model(_ fetch: @escaping SessionListModel<Session>.Fetch) -> SessionListModel<Session> {
        SessionListModel(id: { $0.id }, removalID: { SessionListIdentity.runtime($0, group: "")?.path },
                         fetch: fetch, counts: { _ in counts() })
    }

    private struct PagedSeenFixture {
        let folder: URL
        let model: AppModel
        let list: SessionListModel<Session>
        let hub: FakeHub
        let group: String
        let opened: SessionKey
        let finished: SessionKey
    }

    private var embeddedCountsJSON: String {
        #"{"total":4,"machine":{"m":4},"project":{},"group":{},"state":{"unread":2,"idle":2},"just_finished":1,"revision":"page-r0"}"#
    }
    private var standaloneCountsJSON: String {
        #"{"total":4,"machine":{"m":4},"project":{},"group":{},"state":{"unread":2,"idle":2},"just_finished":1,"revision":"standalone-r0"}"#
    }
    private var filteredEmbeddedCountsJSON: String {
        #"{"total":2,"machine":{"m":2},"project":{},"group":{},"state":{"unread":2},"just_finished":0,"revision":"filtered-r0"}"#
    }
    private func staleSeenPageJSON(withCounts: Bool, malformedCounts: Bool = false, countsJSON: String? = nil) -> String {
        let first = #"{"machine_id":"m","session_id":"s1","status":"done","state":"unread","seen_at":"1970-01-01T00:00:00Z","updated_at":"2026-03-01T00:00:00Z"}"#
        let second = #"{"machine_id":"m","session_id":"s2","status":"done","state":"unread","seen_at":"1970-01-01T00:00:00Z","updated_at":"2026-03-01T00:00:00Z"}"#
        let finished = #"{"machine_id":"m","session_id":"s3","status":"done","state":"idle","seen_at":"1970-01-01T00:00:00Z","updated_at":"2026-03-01T00:00:00Z","work":{"phase":"done","line":"Merged","just_finished":true}}"#
        let seen = #"{"machine_id":"m","session_id":"s4","status":"done","state":"idle","seen_at":"2026-03-01T00:00:00Z","updated_at":"2026-03-01T00:00:00Z"}"#
        let embedded: String
        if malformedCounts { embedded = #","counts":"invalid""# }
        else { embedded = withCounts ? #","counts":\#(countsJSON ?? embeddedCountsJSON)"# : "" }
        return #"{"sessions":[\#(first),\#(second),\#(finished),\#(seen)],"remove":[],"has_more":true,"next_cursor":"next","revision":"r0","total":4\#(embedded)}"#
    }

    private var emptyNextPageJSON: String {
        #"{"sessions":[],"remove":[],"has_more":false,"revision":"r0","total":4}"#
    }

    private func pagedSeenFixture(pageCounts: Bool, embeddedCounts: Bool, malformedCounts: Bool = false) async throws -> PagedSeenFixture {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions") { request in
            if request.query["counts"] == "1" { return Data(self.standaloneCountsJSON.utf8) }
            if request.query["cursor"] == "next" { return Data(self.emptyNextPageJSON.utf8) }
            let counts = request.query["state"] == "unread" ? self.filteredEmbeddedCountsJSON : nil
            let withCounts = embeddedCounts && request.query["with_counts"] == "1"
            return Data(self.staleSeenPageJSON(withCounts: withCounts, malformedCounts: malformedCounts, countsJSON: counts).utf8)
        }
        hub.on("POST", "/api/v1/sessions/m/s1/seen", json: "{}")
        hub.on("POST", "/api/v1/sessions/m/s3/seen", json: "{}")
        let group = "seen-counts-" + UUID().uuidString
        let model = AppModel(stateFolder: folder)
        model.registry = HubRegistry(hubs: [PairedHub(config: hub.client.config, group: group)])
        model.buildLinks()
        let link = try #require(model.link(group))
        link.transportForTests = hub.client.transport
        var features = ["sessions_list", "sessions_just_finished"]
        if pageCounts { features.append("sessions_page_counts") }
        link.received(HubHello(features: features))
        let list = model.sessionLists.list(link, model: model)
        await list.load()
        try #require(list.paged)
        #expect(list.rows.map { $0.needsSeen() } == [true, true, true, false])
        return PagedSeenFixture(folder: folder, model: model, list: list, hub: hub, group: group,
                                opened: SessionKey(group: group, machineID: "m", sessionID: "s1"),
                                finished: SessionKey(group: group, machineID: "m", sessionID: "s3"))
    }

    private func openAndConfirm(_ fixture: PagedSeenFixture) throws {
        fixture.model.visibleSession = fixture.opened
        fixture.model.markSeen(fixture.opened)
        fixture.model.markSeen(fixture.finished)
        var opened = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"m","session_id":"s1","status":"done","state":"idle","seen_at":"2026-03-01T00:00:01Z","updated_at":"2026-03-01T00:00:00Z"}"#.utf8))
        var finished = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"m","session_id":"s3","status":"done","state":"idle","seen_at":"2026-03-01T00:00:01Z","updated_at":"2026-03-01T00:00:00Z"}"#.utf8))
        opened.group = fixture.group
        finished.group = fixture.group
        // An independent answer records both marks before the paged list reads its pre-open rows again.
        fixture.model.applySessions([opened.machineRef: [opened, finished]], complete: false)
    }

    /// Source-compatible access to the additive wire count. Missing decoding is -1; an omitted legitimate zero is 0.
    private func justFinishedCount(_ counts: SessionListCounts?) -> Int {
        guard let counts, let field = Mirror(reflecting: counts).children.first(where: { $0.label == "justFinished" }) else { return -1 }
        let mirror = Mirror(reflecting: field.value)
        guard mirror.displayStyle == .optional else { return field.value as? Int ?? -1 }
        guard let value = mirror.children.first?.value else { return 0 }
        return value as? Int ?? -1
    }
    private func seenCount(_ counts: SessionListCounts?) -> Int {
        guard let idle = counts?.state["idle"] else { return -1 }
        let finished = justFinishedCount(counts)
        return finished < 0 ? -1 : idle - finished
    }

    @Test(arguments: [false, true]) func markingOfflineUpdatesTheVisibleAgentsList(complete: Bool) async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder)
        let hub = FakeHub()
        let group = UUID().uuidString
        model.registry = HubRegistry(hubs: [PairedHub(config: hub.client.config, group: group)])
        model.buildLinks()
        let link = try #require(model.link(group))
        link.transportForTests = hub.client.transport
        link.received(HubHello(features: ["sessions_list"]))
        var newerTurn = false
        hub.on("GET", "/api/v1/sessions") { request in
            if request.query["counts"] == "1" {
                return Data(#"{"total":8000,"machine":{},"group":{},"project":{},"state":{},"revision":"r0"}"#.utf8)
            }
            let time = newerTurn ? "2026-03-02T00:00:00Z" : "2026-03-01T00:00:00Z"
            let first = #"{"machine_id":"m","session_id":"s1","state":"idle","rev":17,"updated_at":"\#(time)","work":{"phase":"done","line":"Merged","just_finished":true}}"#
            let second = #"{"machine_id":"m","session_id":"s2","state":"idle","awaits_reply":true,"work":{"phase":"done","just_finished":true}}"#
            let third = #"{"machine_id":"m","session_id":"s3","state":"unread"}"#
            let extra = complete ? #""has_more":false,"total":3"# : #""has_more":true,"next_cursor":"frozen","total":8000"#
            let revision = newerTurn ? "r1" : "r0"
            return Data(#"{"sessions":[\#(first),\#(second),\#(third)],"remove":[],\#(extra),"revision":"\#(revision)"}"#.utf8)
        }
        var query = SessionListQuery()
        query.legacy = complete
        let page = model.sessionLists.list(link, model: model)
        await page.select(query)
        let key = SessionKey(group: group, machineID: "m", sessionID: "s1")
        let visible = { model.sessionLists.sessions }
        #expect(page.paged != complete && page.complete == complete)
        try #require(visible().map(\.sessionID) == ["s1", "s2", "s3"])
        #expect(visible()[0].needsSeen() && visible()[1].awaitsYourReply(muted: false))
        model.visibleSession = key
        model.markSeen(key)
        model.markSeen([SessionKey(group: group, machineID: "m", sessionID: "s3")])
        // No optimistic state (docs/plans/plan-typed-core.md 2.4): the marks are sent, the rows stay the hub's.
        #expect(model.seenMark(key) != nil && model.latest(key)?.needsSeen() == true)
        #expect(visible().map { $0.needsSeen() } == [true, false, true])
        #expect(visible()[0].rev == 17 && visible()[0].work?.line == "Merged")
        #expect(visible()[1].awaitsYourReply(muted: false) && model.heldInList == key)
        await page.reload() // the same frozen rows arrive while neither local mark has an acknowledgement
        #expect(visible().map { $0.needsSeen() } == [true, false, true])
        #expect(page.total == (complete ? 3 : 8000) && page.hasMore != complete && page.revision == "r0")
        newerTurn = true
        await page.reload()
        #expect(visible().map { $0.needsSeen() } == [true, false, true])
        #expect(visible().map(\.sessionID) == ["s1", "s2", "s3"] && page.revision == "r1")

        if !complete {
            let scope = RuntimeSessionLists.Scope(hub: group, query: SessionListQuery(machine: "m"))
            await model.sessionLists.expand(scope)
            let section = try #require(model.sessionLists.sections[scope])
            #expect(section.rows.map { $0.needsSeen() } == [true, false, true])
            model.markSeen([key])
            #expect(section.rows.map { $0.needsSeen() } == [true, false, true], "the hub's rows until its next answer")
            await page.next()
            #expect(hub.sent("GET", "/api/v1/sessions").contains { $0.query["cursor"] == "frozen" })
        }
    }

    /// Marked rows and the counts embedded in the same answer both stay the hub's until its next answer: nothing is
    /// adjusted locally.
    @Test func markedRowsAndTheirEmbeddedCountsStayTheHubs() async throws {
        let fixture = try await pagedSeenFixture(pageCounts: true, embeddedCounts: true)
        defer { try? FileManager.default.removeItem(at: fixture.folder) }
        try openAndConfirm(fixture)
        await fixture.list.reload() // the same pre-open rows and the counts from that one answer

        // The pre-open page is drawn as the hub sent it (no optimistic state, docs/plans/plan-typed-core.md 2.4).
        #expect(fixture.list.rows.map { $0.needsSeen() } == [true, true, true, false])
        #expect(fixture.list.counts?.revision == "page-r0")
        #expect(fixture.list.counts?.state["unread"] == 2)
        #expect(fixture.list.counts?.state["idle"] == 2)
        #expect(justFinishedCount(fixture.list.counts) == 1)
        #expect(seenCount(fixture.list.counts) == 1)
        #expect(fixture.list.counts?.total == 4 && fixture.list.total == 4)
        #expect(fixture.model.sessionLists.stateCounts?[.unread] == 2)
        #expect(fixture.model.sessionLists.stateCounts?[.all] == 4)
        let requests = fixture.hub.sent("GET", "/api/v1/sessions")
        let rowReads = requests.filter { $0.query["counts"] == nil }
        #expect(rowReads.count == 2 && rowReads.allSatisfy { $0.query["with_counts"] == "1" })
        #expect(requests.allSatisfy { $0.query["counts"] == nil }, "coupled counts never need a separate answer")

        await fixture.list.next() // cursor continuations carry rows only; the first answer's counts stay coupled
        #expect(fixture.list.counts?.revision == "page-r0")
        #expect(fixture.list.counts?.state["unread"] == 2)
        #expect(fixture.list.counts?.state["idle"] == 2)
        let continued = fixture.hub.sent("GET", "/api/v1/sessions")
        #expect(continued.count == 3 && continued.allSatisfy { $0.query["counts"] == nil })
        #expect(continued.last?.query["cursor"] == "next")
        #expect(continued.last?.query["with_counts"] == nil)
    }

    @Test(arguments: [false, true]) func standaloneCountsStayUnadjustedWithoutCountsInTheRowAnswer(pageCounts: Bool) async throws {
        let fixture = try await pagedSeenFixture(pageCounts: pageCounts, embeddedCounts: false)
        defer { try? FileManager.default.removeItem(at: fixture.folder) }
        try openAndConfirm(fixture)
        await fixture.list.reload()

        // The pre-open page is drawn as the hub sent it (no optimistic state, docs/plans/plan-typed-core.md 2.4).
        #expect(fixture.list.rows.map { $0.needsSeen() } == [true, true, true, false])
        // These counts came from another answer: keep every hub value, rather than pairing them with the held rows.
        #expect(fixture.list.counts?.revision == "standalone-r0")
        #expect(fixture.list.revision == "r0")
        #expect(fixture.list.counts?.state["unread"] == 2)
        #expect(fixture.list.counts?.state["idle"] == 2)
        #expect(justFinishedCount(fixture.list.counts) == 1)
        #expect(seenCount(fixture.list.counts) == 1)
        #expect(fixture.list.counts?.total == 4 && fixture.list.total == 4)
        let requests = fixture.hub.sent("GET", "/api/v1/sessions")
        #expect(requests.filter { $0.query["counts"] == "1" }.count == 2)
        let rowReads = requests.filter { $0.query["counts"] == nil }
        #expect(rowReads.allSatisfy { ($0.query["with_counts"] == "1") == pageCounts })
    }

    @Test func filteredRootKeepsStandaloneCountScope() async throws {
        let fixture = try await pagedSeenFixture(pageCounts: true, embeddedCounts: true)
        defer { try? FileManager.default.removeItem(at: fixture.folder) }
        await fixture.list.select(SessionListQuery(state: "unread"))

        #expect(fixture.list.query.state == "unread")
        #expect(fixture.list.counts?.revision == "standalone-r0")
        #expect(fixture.list.counts?.total == 4)
        #expect(fixture.model.sessionLists.stateCounts?[.all] == 4)
        #expect(fixture.model.sessionLists.stateCounts?[.unread] == 2)
        let requests = fixture.hub.sent("GET", "/api/v1/sessions")
        let filteredRows = requests.filter { $0.query["state"] == "unread" && $0.query["counts"] == nil }
        #expect(filteredRows.count == 1 && filteredRows[0].query["with_counts"] == nil)
        let counts = requests.filter { $0.query["counts"] == "1" }
        #expect(counts.count == 1 && counts[0].query["state"] == nil)
    }

    @Test func invalidEmbeddedCountsFallBackToStandalone() async throws {
        let fixture = try await pagedSeenFixture(pageCounts: true, embeddedCounts: true, malformedCounts: true)
        defer { try? FileManager.default.removeItem(at: fixture.folder) }
        try openAndConfirm(fixture)
        await fixture.list.reload()

        // The pre-open page is drawn as the hub sent it (no optimistic state, docs/plans/plan-typed-core.md 2.4).
        #expect(fixture.list.rows.map { $0.needsSeen() } == [true, true, true, false])
        #expect(fixture.list.error == nil)
        #expect(fixture.list.counts?.revision == "standalone-r0")
        #expect(fixture.list.counts?.state["unread"] == 2)
        #expect(fixture.list.counts?.state["idle"] == 2)
        #expect(justFinishedCount(fixture.list.counts) == 1)
        let requests = fixture.hub.sent("GET", "/api/v1/sessions")
        #expect(requests.filter { $0.query["counts"] == "1" }.count == 2)
        #expect(requests.filter { $0.query["counts"] == nil }.allSatisfy { $0.query["with_counts"] == "1" })
    }

    @Test func fetchedPagesDoNotBecomeUrgentOnlyInsertions() throws {
        let first = try [row(0), row(1)]
        let next = try first + [row(2), row(3)]
        #expect(AgentsFeed.appendsPage(next, after: first))
        #expect(!AgentsFeed.appendsPage(first, after: first))
        #expect(!AgentsFeed.appendsPage(try [row(2)] + first, after: first))
        #expect(!AgentsFeed.appendsPage(try [row(1), row(0), row(2)], after: first))
    }

    @Test func firstPageIsFiftyAndTraversalIsFrozen() async throws {
        var requests: [(String?, String?)] = []
        let list = model { q, cursor, since in
            #expect(q.parameters["limit"] == "50")
            #expect(q.parameters["summary"] == "1")
            requests.append((cursor, since))
            let offset = cursor.flatMap(Int.init) ?? 0
            let end = min(offset + 50, 8000)
            return SessionListPage(sessions: try (offset..<end).map { try row($0) }, remove: [], hasMore: end < 8000,
                                   nextCursor: end < 8000 ? String(end) : nil, revision: "r0", total: 8000)
        }
        await list.load()
        #expect(list.rows.count == 50)
        #expect(requests.count == 1)
        #expect(list.total == 8000)
        #expect(list.counts?.state["working"] == 8000)
        for _ in 1..<160 { await list.next() }
        #expect(list.rows.count == 8000)
        #expect(Set(list.rows.map(\.key)).count == 8000)
        #expect(requests.count == 160)
        #expect(!list.hasMore)
    }

    @Test func deltaUpdatesOnlyLoadedRowsAndProtectsFutureFrozenPages() async throws {
        let changed = try row(0, text: "changed")
        let later = try row(50, text: "newer than frozen")
        let list = model { _, cursor, since in
            if since != nil {
                return SessionListPage(sessions: [changed, later], remove: [#"["demo","s1"]"#], hasMore: false, nextCursor: nil, revision: "r1", total: 7999)
            }
            let start = cursor == nil ? 0 : 50
            return SessionListPage(sessions: try (start..<start + 50).map { try row($0) }, remove: [], hasMore: true, nextCursor: String(start + 50), revision: "r0", total: 8000)
        }
        await list.load()
        await list.synchronize()
        #expect(list.rows.count == 49)
        #expect(list.rows.first?.lastText == "changed")
        #expect(!list.rows.contains { $0.sessionID == "s50" })
        #expect(list.revision == "r1")
        await list.next()
        #expect(list.rows.count == 99)
        #expect(list.rows.last { $0.sessionID == "s50" }?.lastText == "newer than frozen")
        #expect(list.total == 7999)
    }

    @Test func aDeltaHandsWhatIsOutsideTheWindowOnWithoutAddingRows() async throws {
        let changed = try row(0, text: "changed")
        let started = try row(9, text: "started after the window was read")
        let gone = try row(8)
        let list = model { _, _, since in
            if since == "r1" { return SessionListPage(sessions: [], remove: [], hasMore: false, nextCursor: nil, revision: "r1", total: 2) }
            if since != nil {
                return SessionListPage(sessions: [changed, started, gone], remove: [#"["demo","s1"]"#, #"["demo","s8"]"#],
                                       hasMore: false, nextCursor: nil, revision: "r1", total: 2)
            }
            return SessionListPage(sessions: [try row(0), try row(1)], remove: [], hasMore: false, nextCursor: nil, revision: "r0", total: 2)
        }
        var outside: [[Session]] = []
        list.outside = { outside.append($0) }
        await list.load()
        await list.synchronize()
        #expect(list.rows.map(\.sessionID) == ["s0"], "the window stays frozen: no row added")
        #expect(list.rows.first?.lastText == "changed")
        #expect(outside.map { $0.map(\.sessionID) } == [["s9"]], "only the new one, not a row in the window nor a removed one")
        await list.synchronize()
        #expect(outside.count == 1, "nothing changed: nothing handed on")
    }

    /// #2003: an agent a to-do started after the Agents list's window was read reached the app only through the list's
    /// delta, which left it out of the session index: the to-do found no agent working and said Follow Up.
    @Test func aToDosNewAgentFromADeltaIsFoundWorking() async throws {
        let group = "test-outside-" + UUID().uuidString
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":2,"machine":{},"project":{},"group":{},"state":{},"revision":"r1"}"#.utf8)
            }
            let json = req.query["since"] == nil
                ? #"{"sessions":[{"machine_id":"demo","session_id":"old","state":"idle"}],"remove":[],"has_more":false,"revision":"r0","total":1}"#
                : #"{"sessions":[{"machine_id":"demo","session_id":"new","state":"working"}],"remove":[],"has_more":false,"revision":"r1","total":2}"#
            return Data(json.utf8)
        }
        let link = HubLink(group: group, config: ServerConfig(url: URL(string: "https://fake.invalid")!, token: "t"),
                           pins: PinsStore(deps: .init(api: { nil }, report: { _ in }, suffix: group)))
        link.transportForTests = hub.client.transport
        let model = AppModel()
        let list = model.sessionLists.list(link, model: model)
        await list.load()
        let todo = TodoItem(id: "t", title: "Task", agents: [TodoItem.Agent(machineID: "demo", sessionID: "new")])
        let lookup = { TodosLogic.makeSessionLookup(model.allSessions.filter { $0.group == group }) }
        #expect(TodosLogic.todoStatus(todo, lookup: lookup()) == .followup, "before the delta: not found, as the bug showed")
        await list.synchronize()
        #expect(list.rows.map(\.sessionID) == ["old"])
        #expect(model.latest(SessionKey(group: group, machineID: "demo", sessionID: "new"))?.state == .working)
        #expect(TodosLogic.todoStatus(todo, lookup: lookup()) == .working)
    }

    @Test func incompleteDeltaDoesNotAdvanceOrPartiallyApply() async throws {
        var failing = true
        let list = model { _, cursor, since in
            if since != nil {
                #expect(since == "r0")
                if cursor != nil && failing { throw APIError(status: 503, message: "retry") }
                return SessionListPage(sessions: [try row(cursor == nil ? 0 : 1, text: "new")], remove: [],
                                       hasMore: cursor == nil, nextCursor: cursor == nil ? "delta" : nil, revision: "r1", total: 8000)
            }
            return SessionListPage(sessions: [try row(0), try row(1)], remove: [], hasMore: false, nextCursor: nil, revision: "r0", total: 8000)
        }
        await list.load()
        await list.synchronize()
        #expect(list.revision == "r0")
        #expect(list.rows.allSatisfy { $0.lastText == "" })
        failing = false
        await list.synchronize()
        #expect(list.revision == "r1")
        #expect(list.rows.allSatisfy { $0.lastText == "new" })
    }

    @Test func expiredRevisionGetsANewBaseline() async throws {
        var calls = 0
        let list = model { _, _, since in
            calls += 1
            if since == "r0" { throw APIError(status: 409, message: "expired", fields: ["code": "revision_expired"]) }
            return SessionListPage(sessions: [try row(calls)], remove: [], hasMore: false, nextCursor: nil,
                                   revision: calls == 1 ? "r0" : "r2", total: 8000)
        }
        await list.load()
        await list.synchronize()
        #expect(list.revision == "r2")
        #expect(list.rows.count == 1)
        #expect(calls <= 4)
    }

    /// Reaching the end of a list open longer than the hub keeps its frozen window: the list used to start over from
    /// its first 50 rows, and the scroll view put the reader near the top.
    @Test func expiredCursorAtTheEndKeepsTheScrolledRows() async throws {
        var expired = false
        var requests: [String?] = []
        let list = model { _, cursor, _ in
            requests.append(cursor)
            if expired, cursor == "100" { throw APIError(status: 409, message: "expired", fields: ["code": "cursor_expired"]) }
            let offset = cursor.flatMap { Int($0.trimmingCharacters(in: .letters)) } ?? 0
            let end = min(offset + 50, 400)
            let prefix = expired ? "f" : ""
            return SessionListPage(sessions: try (offset..<end).map { try row($0) }, remove: [], hasMore: end < 400,
                                   nextCursor: end < 400 ? prefix + String(end) : nil, revision: expired ? "r1" : "r0", total: 400)
        }
        await list.load()
        await list.next()
        #expect(list.rows.count == 100)
        var lengths: [Int] = []
        list.changed = { lengths.append($0.count) }
        expired = true
        requests = []
        await list.next()
        #expect(requests == ["100", nil, "f50", "f100"])
        #expect(lengths.allSatisfy { $0 >= 100 })
        #expect(list.rows.count == 150)
        #expect(list.rows.map(\.sessionID) == (0..<150).map { "s\($0)" })
        #expect(list.revision == "r1")
        #expect(list.error == nil)
        #expect(list.hasMore)
        await list.next()
        #expect(requests.last == "f150")
        #expect(list.rows.count == 200)
    }

    /// The fresh window changing mid-read fails the read once and keeps the rows; it never starts over from 50.
    @Test func revisionChangeWhileRereadingKeepsTheRows() async throws {
        var expired = false
        var freshReads = 0
        let list = model { _, cursor, _ in
            if expired, cursor == "100" { throw APIError(status: 409, message: "expired", fields: ["code": "cursor_expired"]) }
            let offset = cursor.flatMap { Int($0.trimmingCharacters(in: .letters)) } ?? 0
            let end = min(offset + 50, 400)
            var revision = "r0"
            if expired { freshReads += 1; revision = freshReads == 1 ? "r1" : "r2" }
            let prefix = expired ? "f" : ""
            return SessionListPage(sessions: try (offset..<end).map { try row($0) }, remove: [], hasMore: end < 400,
                                   nextCursor: end < 400 ? prefix + String(end) : nil, revision: revision, total: 400)
        }
        await list.load()
        await list.next()
        var lengths: [Int] = []
        list.changed = { lengths.append($0.count) }
        expired = true
        await list.next()
        #expect(lengths.allSatisfy { $0 >= 100 })
        #expect(list.rows.count == 100)
        #expect(list.error != nil)
    }

    @Test func queryChangeFencesLateAnswers() async throws {
        let list = model { q, _, _ in
            if q.text == "old" { try? await Task.sleep(for: .milliseconds(100)) }
            return SessionListPage(sessions: [try row(q.text == "old" ? 0 : 1)], remove: [], hasMore: false, nextCursor: nil, revision: "r0", total: 1)
        }
        let old = Task { await list.select(SessionListQuery(text: "old")) }
        await Task.yield()
        await list.select(SessionListQuery(text: "new"))
        await old.value
        #expect(list.rows.map(\.sessionID) == ["s1"])
        #expect(list.query.text == "new")
    }

    @Test func legacyEnvelopeKeepsFullListAndNoCountsRequest() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[{"session_id":"a"},{"session_id":"b"}]}"#)
        var countCalls = 0
        let list = SessionListModel<Session>(id: { $0.id }, removalID: { $0 },
            fetch: { try await hub.client.sessionListPage($0, cursor: $1, since: $2) }, counts: { _ in countCalls += 1; return counts() })
        await list.load()
        await list.next()
        #expect(list.rows.count == 2)
        #expect(!list.paged && !list.hasMore)
        #expect(countCalls == 0)
        #expect(hub.sent("GET", "/api/v1/sessions").count == 1)
    }

    @Test func runtimeHTTPUsesOpaqueTokensAndAllFilters() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[],"remove":[],"revision":"opaque","total":8000,"has_more":false}"#)
        let query = SessionListQuery(state: "working", machine: "demo", project: "/demo/project", group: "space", source: "runtime", provider: "codex", text: "search")
        _ = try await hub.client.sessionListPage(query, cursor: "a+/=", since: "revision+/=")
        let sent = try #require(hub.sent("GET", "/api/v1/sessions").first)
        #expect(sent.query["cursor"] == "a+/=")
        #expect(sent.query["since"] == "revision+/=")
        #expect(sent.query["machine_id"] == "demo")
        #expect(sent.query["project"] == "/demo/project")
        #expect(sent.query["group"] == "space")
        #expect(sent.query["state"] == "working")
        #expect(sent.query["q"] == "search")
    }

    @Test func personalListRebindsCredentialsAndHubButReusesAnUnchangedBaseline() throws {
        let hub = FakeHub()
        let model = PersonalAgentListModel()
        model.connect(hub.client)
        let first = try #require(model.page)
        model.connect(hub.client)
        #expect(model.page === first)
        let credential = APIClient(config: ServerConfig(url: hub.client.config.url, token: "changed-fixture-token"))
        model.connect(credential)
        let second = try #require(model.page)
        #expect(second !== first)
        model.connect(APIClient(config: credential.config, group: "other"))
        #expect(model.page !== second)
    }

    @Test func aRenameCannotTurnAnExistingDetailIntoNotFound() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions") { request in
            #expect(request.query["limit"] == "50")
            #expect(request.query["summary"] == "0")
            let sessions = request.query["q"] == nil ? #"[{"machine_id":"demo","session_id":"s1","title":"renamed","queued":["full detail"]}]"# : "[]"
            return Data(#"{"sessions":\#(sessions),"has_more":false,"revision":"r1","total":1}"#.utf8)
        }
        let detail = try await hub.client.sessionListDetail(SessionKey(machineID: "demo", sessionID: "s1"), title: "old title")
        #expect(detail?.title == "renamed")
        #expect(detail?.queued == ["full detail"])
        #expect(hub.sent("GET", "/api/v1/sessions").count == 2)
    }

    @Test func aHubWithLookupIsAskedOnceForTheExactSession() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[{"machine_id":"demo","session_id":"s1","title":"t","queued":["full detail"]}],"total":1}"#)
        var client = hub.client
        client.sessionLookup = true
        let detail = try await client.sessionListDetail(SessionKey(machineID: "demo", sessionID: "s1"), title: "any title")
        #expect(detail?.queued == ["full detail"])
        let sent = hub.sent("GET", "/api/v1/sessions")
        #expect(sent.count == 1)
        #expect(sent.first?.query == ["machine_id": "demo", "session_id": "s1", "summary": "0"])
    }

    @Test func aHubWithoutLookupStillPages() async throws {
        let hub = FakeHub()
        var calls = 0
        hub.on("GET", "/api/v1/sessions") { request in
            calls += 1
            #expect(request.query["session_id"] == nil)
            if calls == 1 { return Data(#"{"sessions":[{"machine_id":"demo","session_id":"other"}],"has_more":true,"next_cursor":"c1","revision":"r1","total":2}"#.utf8) }
            #expect(request.query["cursor"] == "c1")
            return Data(#"{"sessions":[{"machine_id":"demo","session_id":"s1","title":"t"}],"has_more":false,"revision":"r1","total":2}"#.utf8)
        }
        let detail = try await hub.client.sessionListDetail(SessionKey(machineID: "demo", sessionID: "s1"), title: "")
        #expect(detail?.sessionID == "s1")
        #expect(calls == 2)
    }

    @Test func aSessionNoMachineListsIsNilNotAnError() async throws {
        let lookup = FakeHub()
        lookup.on("GET", "/api/v1/sessions", json: #"{"sessions":[],"total":0}"#)
        var client = lookup.client
        client.sessionLookup = true
        #expect(try await client.sessionListDetail(SessionKey(machineID: "demo", sessionID: "gone"), title: "") == nil)
        let paged = FakeHub()
        paged.on("GET", "/api/v1/sessions", json: #"{"sessions":[{"machine_id":"demo","session_id":"other"}],"has_more":false,"revision":"r1","total":1}"#)
        #expect(try await paged.client.sessionListDetail(SessionKey(machineID: "demo", sessionID: "gone"), title: "") == nil)
    }

    /// A chat model whose group lists sessions by page (the guard of the background detail read), reading through `hub`.
    private func chatModel(_ hub: FakeHub, key: SessionKey, subscriber: UUID) async -> AppModel {
        let model = AppModel()
        let list = SessionListModel<Session>(id: { $0.id }, removalID: { _ in nil },
            fetch: { _, _, _ in SessionListPage(sessions: [], remove: [], hasMore: false, nextCursor: nil, revision: "r1", total: 0) },
            counts: { _ in counts() })
        await list.load()
        model.sessionLists.setForTests(list, group: key.group)
        var client = hub.client
        client.group = key.group
        client.sessionLookup = true
        model.apiForTests = client
        // An opened chat that has its first page, so subscribing starts nothing but the detail read.
        model.chat(key).apply([], span: ItemSpan(history: "old", from: nil, to: 0), backlog: true, hasMore: false)
        model.subscribe(key, by: subscriber)
        return model
    }

    /// Subscribing starts the detail read on its own task; wait (up to 2 s) for what it leaves behind.
    private func eventually(_ done: @MainActor () -> Bool) async {
        for _ in 0..<200 where !done() { try? await Task.sleep(for: .milliseconds(10)) }
    }

    @Test func aChatOnAnUnlistedSessionShowsNoError() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[],"total":0}"#)
        hub.on("GET", "/api/v1/sessions/demo/gone/info") { _ in
            throw APIError(status: 404, message: "", rawBody: Data("{}".utf8))
        }
        let key = SessionKey(group: "detail-fixture", machineID: "demo", sessionID: "gone")
        let model = await chatModel(hub, key: key, subscriber: UUID())
        await eventually { hub.sent("GET", "/api/v1/sessions").count >= 1 }
        // Nothing to wait for when the answer is "no error". A read asked for while the first still runs returns at
        // once, so a second request means the first has finished; that read also ran to its end inside this await.
        for _ in 0..<200 where hub.sent("GET", "/api/v1/sessions").count < 2 {
            await model.refreshSessionDetail(key)
            try? await Task.sleep(for: .milliseconds(10))
        }
        #expect(hub.sent("GET", "/api/v1/sessions").count == 2)
        #expect(model.chat(key).error == nil)
        #expect(model.latest(key) == nil)
    }

    /// A complete (non-paged) hub's filtered Agents list never lands another manager's row; opening that chat still
    /// fetches it (#8748), so the composer can send when the Agent allows it.
    @Test func openingAMissingRowOnACompleteHubFetchesItEnabled() async throws {
        let hub = FakeHub()
        let id = UUID().uuidString.lowercased()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[{"machine_id":"macbook","session_id":"\#(id)","title":"Other","manager":"m-other","state":"working","status":"working"}]}"#)
        let key = SessionKey(group: "complete-fixture", machineID: "macbook", sessionID: id)
        let model = await completeChatModel(hub, key: key)
        model.open(key)
        await eventually { model.latest(key) != nil }
        #expect(model.latest(key)?.canSend == true)
        #expect(model.missingSessionReason(key) == nil)
        #expect(hub.sent("GET", "/api/v1/sessions").contains(where: { (request: LocalRequest) -> Bool in
            request.query["machine_id"] == "macbook" && request.query["session_id"] == id
        }))
    }

    /// After the missing row is in the index, a later filtered complete landing must not clear it while the chat is open.
    @Test func aFilteredCompleteLandingKeepsAnOpenMissingRow() async throws {
        let hub = FakeHub()
        let id = UUID().uuidString.lowercased()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[{"machine_id":"macbook","session_id":"\#(id)","title":"Other","manager":"m-other","state":"working","status":"working"}]}"#)
        let key = SessionKey(group: "complete-fixture", machineID: "macbook", sessionID: id)
        let model = await completeChatModel(hub, key: key)
        model.open(key)
        await eventually { model.latest(key) != nil }
        let other = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"server","session_id":"main","title":"Persona","assistant":true,"manager":"assistant","state":"idle","status":"idle"}"#.utf8))
        var stamped = other
        stamped.group = key.group
        model.landCompleteSessionList([stamped], group: key.group, manager: "assistant")
        #expect(model.latest(key)?.sessionID == id, "the open other-manager row must survive a filtered landing")
        #expect(model.latest(key)?.canSend == true)
    }

    /// The open chat of another manager keeps its space's other tabs of that manager across a filtered landing too: its
    /// strip lists them (`siblings(of:)`, #21412). That manager's row in another space, and a row of the filter's manager
    /// that left the list, still go; so do the kept tabs once the chat is no longer open.
    @Test func aFilteredCompleteLandingKeepsTheOpenChatsSpaceMates() async throws {
        let hub = FakeHub()
        let id = UUID().uuidString.lowercased()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[{"machine_id":"macbook","session_id":"\#(id)","title":"Open","manager":"m-other","state":"idle","status":"idle","space_kind":"herdr","space_id":"w1","pane_id":"w1:p1"}]}"#)
        let key = SessionKey(group: "complete-fixture", machineID: "macbook", sessionID: id)
        let model = await completeChatModel(hub, key: key)
        model.open(key)
        await eventually { model.latest(key) != nil }
        func row(_ sid: String, manager: String, space: String, pane: String) throws -> Session {
            var s = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"macbook","session_id":"\#(sid)","title":"\#(sid)","manager":"\#(manager)","state":"working","status":"working","space_kind":"herdr","space_id":"\#(space)","pane_id":"\#(pane)"}"#.utf8))
            s.group = key.group
            return s
        }
        let mate = try row("mate", manager: "m-other", space: "w1", pane: "w1:p2")
        let elsewhere = try row("elsewhere", manager: "m-other", space: "w2", pane: "w2:p1")
        let mine = try row("mine", manager: "assistant", space: "w1", pane: "w1:p3")
        let open = try #require(model.latest(key))
        model.applySessions([key.machineRef: [open, mate, elsewhere, mine]])
        var main = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"server","session_id":"main","title":"Persona","assistant":true,"manager":"assistant","state":"idle","status":"idle"}"#.utf8))
        main.group = key.group

        model.landCompleteSessionList([main], group: key.group, manager: "assistant")
        #expect(model.latest(key) != nil, "the open other-manager chat stays")
        #expect(model.latest(mate.key) != nil, "its space's other tab of the same manager stays")
        #expect(model.siblings(of: key).map(\.sessionID).contains("mate"))
        #expect(model.latest(elsewhere.key) == nil, "that manager's row in another space goes")
        #expect(model.latest(mine.key) == nil, "a row of the filter's manager that left the list goes")

        model.openChat = nil
        model.landCompleteSessionList([main], group: key.group, manager: "assistant")
        #expect(model.latest(mate.key) == nil, "the kept tab goes once the chat is no longer open")
    }

    /// A held row of the landing's own manager that left the list, or any held row on an unfiltered landing, still drops
    /// (#8748 round 2): deleted / archived Agents must not keep the composer enabled.
    @Test func aHeldRowOfTheFilterOrAnUnfilteredLandingIsDropped() async throws {
        let hub = FakeHub()
        let sameID = UUID().uuidString.lowercased()
        let otherID = UUID().uuidString.lowercased()
        hub.on("GET", "/api/v1/sessions") { request in
            let sid = request.query["session_id"] ?? ""
            if sid == sameID {
                return Data(#"{"sessions":[{"machine_id":"macbook","session_id":"\#(sameID)","title":"Mine","manager":"assistant","state":"working","status":"working"}]}"#.utf8)
            }
            if sid == otherID {
                return Data(#"{"sessions":[{"machine_id":"macbook","session_id":"\#(otherID)","title":"Other","manager":"m-other","state":"working","status":"working"}]}"#.utf8)
            }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        let sameKey = SessionKey(group: "complete-fixture", machineID: "macbook", sessionID: sameID)
        let otherKey = SessionKey(group: "complete-fixture", machineID: "macbook", sessionID: otherID)
        let model = await completeChatModel(hub, key: sameKey)
        model.open(sameKey)
        await eventually { model.latest(sameKey) != nil }
        let kept = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"server","session_id":"main","title":"Persona","assistant":true,"manager":"assistant","state":"idle","status":"idle"}"#.utf8))
        var stamped = kept
        stamped.group = sameKey.group
        model.landCompleteSessionList([stamped], group: sameKey.group, manager: "assistant")
        #expect(model.latest(sameKey) == nil, "a row of the filter that left the list is dropped")

        model.open(otherKey)
        await eventually { model.latest(otherKey) != nil }
        model.landCompleteSessionList([stamped], group: otherKey.group, manager: nil)
        #expect(model.latest(otherKey) == nil, "an unfiltered landing drops a missing held row")
    }

    /// A retained other-manager row on a complete hub must refresh on `sessions_list`: list-mode hubs no longer push
    /// full snapshots, so without a detail read the open chat would keep a stale `canSend` / `isStopped` (#8748).
    @Test func aRetainedRowRefreshesOnASessionsListHint() async throws {
        let hub = FakeHub()
        let id = UUID().uuidString.lowercased()
        var payload = #"{"sessions":[{"machine_id":"macbook","session_id":"\#(id)","title":"Other","manager":"m-other","state":"working","status":"working"}]}"#
        hub.on("GET", "/api/v1/sessions") { _ in Data(payload.utf8) }
        let key = SessionKey(group: "complete-fixture", machineID: "macbook", sessionID: id)
        let model = await completeChatModel(hub, key: key)
        let owner = UUID()
        model.open(key)
        model.subscribe(key, by: owner)
        await eventually { model.latest(key) != nil }
        let other = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"server","session_id":"main","title":"Persona","assistant":true,"manager":"assistant","state":"idle","status":"idle"}"#.utf8))
        var stamped = other
        stamped.group = key.group
        model.landCompleteSessionList([stamped], group: key.group, manager: "assistant")
        #expect(model.latest(key)?.canSend == true)

        payload = #"{"sessions":[{"machine_id":"macbook","session_id":"\#(id)","title":"Other","manager":"m-other","status":"offline","state":"offline","capabilities":{"read":true,"terminal":true},"read_only_reason":"stopped"}]}"#
        let beforeStop = hub.sent("GET", "/api/v1/sessions").count
        model.handle(.sessionsList(revision: "r-stopped"), group: key.group)
        await eventually { model.latest(key)?.isStopped == true }
        #expect(model.latest(key)?.canSend == false)
        #expect(hub.sent("GET", "/api/v1/sessions").count > beforeStop)

        payload = #"{"sessions":[]}"#
        hub.on("GET", "/api/v1/sessions/macbook/\(id)/info") { _ in
            throw APIError(status: 404, message: "", rawBody: Data("{}".utf8))
        }
        model.handle(.sessionsList(revision: "r-gone"), group: key.group)
        await eventually { model.latest(key) == nil && model.missingSessionReason(key) != nil }
        #expect(model.missingSessionReason(key) == String(localized: "This conversation isn't available"))
    }

    /// When the hub answers with no row, the composer gets a reason instead of a silent disable (#8748).
    @Test func aMissingRowShowsAComposerReason() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[],"total":0}"#)
        let key = SessionKey(group: "complete-fixture", machineID: "macbook", sessionID: UUID().uuidString.lowercased())
        let model = await completeChatModel(hub, key: key)
        model.open(key)
        await eventually { model.missingSessionReason(key) != nil }
        #expect(model.latest(key) == nil)
        #expect(model.missingSessionReason(key) == String(localized: "This conversation isn't available"))
    }

    /// A complete-list fixture: no paged revision, so detail recovery used to no-op before #8748.
    private func completeChatModel(_ hub: FakeHub, key: SessionKey) async -> AppModel {
        let model = AppModel()
        model.forgetRestoredForTests()
        let list = SessionListModel<Session>(id: { $0.id }, removalID: { _ in nil },
            fetch: { _, _, _ in SessionListPage(sessions: [], remove: nil, hasMore: nil, nextCursor: nil, revision: nil, total: nil) },
            counts: { _ in counts() })
        await list.load()
        model.sessionLists.setForTests(list, group: key.group)
        var client = hub.client
        client.group = key.group
        client.sessionLookup = true
        model.apiForTests = client
        return model
    }

    @Test func aChatOnAListedSessionTakesItsCompleteRow() async throws {
        let hub = FakeHub()
        let id = UUID().uuidString.lowercased()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[{"machine_id":"demo","session_id":"\#(id)","title":"t","queued":["full detail"]}],"total":1}"#)
        let key = SessionKey(group: "detail-fixture", machineID: "demo", sessionID: id)
        let model = await chatModel(hub, key: key, subscriber: UUID())
        await eventually { model.latest(key) != nil }
        #expect(model.latest(key)?.queued == ["full detail"])
        #expect(model.chat(key).error == nil)
    }

    @Test func aHintSaysWhichRowsChangedOnlyWhenWellFormed() throws {
        func changes(_ json: String) -> SessionListChanges? {
            guard case .sessionsList(_, let changes, _)? = ServerEvent.decode(Data(json.utf8)) else { Issue.record("hint lost: \(json)"); return nil }
            return changes
        }
        let named = changes(#"{"changed":[["demo","s1"],["mac/2","s/2"]],"revision":"r2","since":"r1","type":"sessions_list"}"#)
        #expect(named?.since == "r1")
        #expect(named?.names(SessionKey(group: "g", machineID: "demo", sessionID: "s1")) == true)
        #expect(named?.names(SessionKey(group: "g", machineID: "mac/2", sessionID: "s/2")) == true)
        #expect(named?.names(SessionKey(group: "g", machineID: "demo", sessionID: "s2")) == false)
        #expect(changes(#"{"changed":[],"revision":"r2","since":"r1","type":"sessions_list"}"#)?.since == "r1", "nothing named")
        #expect(changes(#"{"changed":[["demo"]],"revision":"r2","since":"r1","type":"sessions_list"}"#) == nil, "not a pair")
        #expect(changes(#"{"changed":[["demo","s1"]],"revision":"r2","type":"sessions_list"}"#) == nil, "no since")
        #expect(changes(#"{"changed":[["demo","s1"]],"revision":"r2","since":7,"type":"sessions_list"}"#) == nil, "since of another shape")
        #expect(changes(#"{"changed":[["demo",1]],"revision":"r2","since":"r1","type":"sessions_list"}"#) == nil, "an id of another shape")
    }

    /// An open chat reads its own row again only for a hint that may be about it (#9479, the web's rule since #6685): one
    /// that starts where its last exact answer stands and does not name it moves that answer to its revision instead.
    @Test func aHintAboutOtherSessionsLeavesAnOpenChatsRowUnread() async throws {
        let hub = FakeHub()
        let id = UUID().uuidString.lowercased()
        var revision = "r1"
        hub.on("GET", "/api/v1/sessions") { _ in
            Data(#"{"sessions":[{"machine_id":"demo","session_id":"\#(id)","title":"t"}],"total":1,"revision":"\#(revision)"}"#.utf8)
        }
        let key = SessionKey(group: "detail-fixture", machineID: "demo", sessionID: id)
        let model = await chatModel(hub, key: key, subscriber: UUID())
        await eventually { model.latest(key) != nil }
        let reads = { hub.sent("GET", "/api/v1/sessions").count }
        #expect(reads() == 1)
        func hint(_ to: String, since: String?, naming: [String] = []) {
            let changes = since.map { SessionListChanges(since: $0, changed: naming.map { ("demo", $0) }) }
            model.handle(.sessionsList(revision: to, changes: changes), group: key.group)
        }

        hint("r2", since: "r1", naming: ["someone-else"])
        hint("r3", since: "r2")
        await eventually { reads() > 1 } // a read these started would show within this wait
        #expect(reads() == 1, "two hints about other sessions, chained from the answer: nothing to read")

        revision = "r4"
        hint("r4", since: "r3", naming: [id])
        await eventually { reads() == 2 }
        #expect(reads() == 2, "a hint that names it reads")
        await eventually { model.passesOver(key, revision: "r5", changes: SessionListChanges(since: "r4", changed: [])) }

        hint("r6", since: "r1", naming: ["someone-else"])
        await eventually { reads() == 3 }
        #expect(reads() == 3, "a hint from another starting point reads")

        hint("r7", since: nil)
        await eventually { reads() == 4 }
        #expect(reads() == 4, "a hint that cannot say reads")
    }

    @Test func aFailedDetailReadStillShowsItsError() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions") { _ in throw APIError(status: 500, message: "hub broke") }
        let key = SessionKey(group: "detail-fixture", machineID: "demo", sessionID: UUID().uuidString.lowercased())
        let model = await chatModel(hub, key: key, subscriber: UUID())
        await eventually { model.chat(key).error != nil }
        #expect(model.chat(key).error == "hub broke")
    }

    @Test func theHubLinkOffersLookupOnlyWhenTheHelloDoes() {
        let group = "test-lookup-" + UUID().uuidString
        let config = ServerConfig(url: URL(string: "https://fake.invalid")!, token: "t")
        let link = HubLink(group: group, config: config, pins: PinsStore(deps: .init(api: { nil }, report: { _ in }, suffix: group)))
        #expect(!link.api.sessionLookup, "never heard of: the paged lookup, which every paged hub has")
        link.received(HubHello(features: ["sessions_list", "sessions_lookup"]))
        #expect(link.api.sessionLookup)
        link.received(HubHello(features: ["sessions_list"]))
        #expect(!link.api.sessionLookup, "a hub rolled back")
    }

    @Test func aManualScrollCancelsAPendingRestore() async throws {
        let reader = ReaderAnchor()
        var restored = false
        reader.shown = { (0...100, false) }
        reader.reveal = { _, _ in restored = true }
        reader.row("demo/s0", top: 50)
        reader.willChange()
        reader.gone("demo/s0")
        reader.cancel()
        try await Task.sleep(for: .milliseconds(20))
        #expect(!restored)
    }

    @Test func summaryWaitingAndDetailsDoNotConflict() throws {
        let summary = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"demo","session_id":"s0","state":"idle","waiting":true,"background_count":2,"running_subagents":1,"running_workflows":1}"#.utf8))
        #expect(summary.isWaiting)
        #expect(summary.listBackgroundCount == 2)
        var full = try row(0)
        full.permissionMode = "plan"
        full.effort = "high"
        full.ultracode = true
        full.queued = ["next"]
        full.suggestion = "Review before sending"
        full.suggestionRisky = true
        full.listWaiting = nil
        let merged = summary.preservingDetails(from: full)
        #expect(merged.permissionMode == "plan")
        // A list row has no ultracode: the mark on the agent's to-do stays (#12).
        #expect(merged.ultracode == true)
        #expect(merged.queued == ["next"])
        #expect(merged.suggestion == "Review before sending" && merged.suggestionRisky)
        #expect(merged.state == .idle)
        #expect(merged.isWaiting)
        let shaped = AgentsFeed.shape([summary], searching: false).sessions[0]
        #expect(shaped.isWaiting)
    }

    @Test func negotiatedHintsAreNotRowRevisionsAndWatchIsUnchanged() throws {
        let query = LiveConnection.queryItems(EventCursor(), sessionList: true)
        #expect(query.first?.value?.contains("sessions_list") == true)
        #expect(LiveConnection.queryItems(EventCursor()).first?.value?.contains("sessions_list") == false)
        #expect(query.first?.value?.contains("sessions_list_changes") == true, "asks which rows each hint is about (#9479)")
        let ev = ServerEvent.decode(Data(#"{"type":"sessions_list","revision":"opaque"}"#.utf8))
        guard case .sessionsList(let revision, let changes, _)? = ev?.stamped("other") else { Issue.record("hint lost"); return }
        #expect(revision == "opaque")
        #expect(changes == nil, "no starting point: could be about any row")
        #expect(SessionListIdentity.runtime(#"["machine/with/slashes","session/with/slashes"]"#, group: "other") ==
                SessionKey(group: "other", machineID: "machine/with/slashes", sessionID: "session/with/slashes"))
    }

    /// A paging hub's fake for the complete fallback (#3759): `count` rows in pages of up to 200 under revision
    /// `r<epoch>.<n>`; `since` answers what `change` did after that revision; an old epoch (a hub restart) is 409.
    @MainActor private final class CompleteHub {
        let hub = FakeHub()
        var rows: [String] = []
        var epoch = 0
        var n = 0
        var changed: [String] = []
        var removed: [String] = []
        var baselines = 0, deltas = 0, legacy = 0, counts = 0
        var revision: String { "r\(epoch).\(n)" }
        init(count: Int) {
            rows = (0..<count).map { Self.row($0, "idle") }
            hub.on("GET", "/api/v1/sessions") { [unowned self] request in try self.answer(request.query) }
        }
        static func row(_ n: Int, _ text: String) -> String {
            #"{"machine_id":"demo","session_id":"s\#(n)","title":"Agent \#(n)","state":"idle","last_text":"\#(text)"}"#
        }
        var client: APIClient { var c = hub.client; c.sessionList = true; return c }
        /// One hint's worth of change: a row's new line (and a new or a gone session now and then).
        func change(_ k: Int) {
            n += 1
            let row = Self.row(k % 10, "round \(k)")
            rows[k % 10] = row
            changed = [row]
            removed = []
            if k % 20 == 7 { let new = Self.row(1000 + k, "started"); rows.append(new); changed.append(new) }
            if k % 30 == 11, let gone = try? JSON.decoder.decode(Session.self, from: Data(rows.removeLast().utf8)) {
                removed = [#"["demo","\#(gone.sessionID)"]"#]
            }
        }
        private func answer(_ q: [String: String]) throws -> Data {
            if q.isEmpty { legacy += 1; return Data(#"{"sessions":[\#(rows.joined(separator: ","))]}"#.utf8) }
            if q["counts"] == "1" { counts += 1 }
            #expect(q["summary"] == "0" && q["limit"] == "200", "complete rows in the largest pages")
            #expect(q["state"] == nil && q["q"] == nil && q["machine_id"] == nil, "the view filters by itself")
            if let since = q["since"] {
                deltas += 1
                guard since.hasPrefix("r\(epoch).") else {
                    throw APIError(status: 409, message: "expired", fields: ["code": "revision_expired"])
                }
                let removes = removed.map { "\"\($0.replacingOccurrences(of: "\"", with: "\\\""))\"" }
                let json = #"{"sessions":[\#(since == revision ? "" : changed.joined(separator: ","))],"remove":[\#(since == revision ? "" : removes.joined(separator: ","))],"has_more":false,"revision":"\#(revision)","total":\#(rows.count)}"#
                return Data(json.utf8)
            }
            baselines += 1
            let start = Int(q["cursor"] ?? "0") ?? 0
            let end = min(start + 200, rows.count)
            let more = end < rows.count
            return Data(#"{"sessions":[\#(rows[start..<end].joined(separator: ","))],"remove":[],"has_more":\#(more),\#(more ? #""next_cursor":"\#(end)","# : "")"revision":"\#(revision)","total":\#(rows.count)}"#.utf8)
        }
    }

    /// Decoding a baseline runs off the main actor: wait by time, not by a number of yields.
    private func waitForList(_ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now + .seconds(10)
        while !condition(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(2)) }
        try #require(condition(), "the list did not reach the expected state")
    }

    private func complete(_ fake: CompleteHub) -> SessionListModel<Session> {
        let client = fake.client
        return SessionListModel<Session>(id: { $0.id }, removalID: { SessionListIdentity.runtime($0, group: "")?.path },
            fetch: { try await client.sessionListPage($0, cursor: $1, since: $2) },
            counts: { _ in fake.counts += 1; return SessionListCounts(total: 0, machine: [:], project: [:], group: [:], state: [:], revision: "") },
            waitForHints: {})
    }

    /// #3759: the grouped (default) Agents list re-read the whole list for every `sessions_list` hint, about once a
    /// second while agents worked. A minute of hints after the first load now reads no complete list at all.
    @Test func aMinuteOfHintsReadsTheCompleteListOnlyOnce() async throws {
        let fake = CompleteHub(count: 266)
        let list = complete(fake)
        var landed: [[Session]] = []
        list.changed = { landed.append($0) }
        await list.select(SessionListQuery(legacy: true))
        #expect(list.rows.count == 266 && list.complete && !list.paged && !list.hasMore)
        #expect(fake.baselines == 2, "one complete baseline: two pages of 200")
        for k in 0..<120 { // two hints a second
            fake.change(k)
            list.invalidate(revision: fake.revision)
            try await waitForList { list.revision == fake.revision && !list.loading }
            list.invalidate(revision: fake.revision) // the same revision again (a burst's repeat, a reconnect)
        }
        try await waitForList { fake.deltas == 120 }
        for _ in 0..<20 { await Task.yield() }
        #expect(fake.baselines == 2, "no complete read after the first")
        #expect(fake.legacy == 0, "never the no-query list")
        #expect(fake.deltas == 120, "one small read a hint; a held revision reads nothing")
        #expect(fake.counts == 0, "a complete copy counts its own rows")
        #expect(list.rows.count == fake.rows.count)
        #expect(Set(list.rows.map(\.sessionID)) == Set(fake.rows.compactMap { try? JSON.decoder.decode(Session.self, from: Data($0.utf8)).sessionID }))
        #expect(list.rows.first { $0.sessionID == "s9" }?.lastText == "round 119")
        #expect(landed.last?.count == list.rows.count, "the app gets the complete list after each change")
    }

    /// Each hub restart expires the revision. The baseline is rebuilt every time, not only after the first restart.
    @Test func everyHubRestartRebuildsTheCompleteCopy() async throws {
        let fake = CompleteHub(count: 250)
        let list = complete(fake)
        await list.select(SessionListQuery(legacy: true))
        for restart in 1...3 {
            fake.epoch = restart
            fake.change(restart)
            list.invalidate(revision: fake.revision)
            try await waitForList { list.revision == fake.revision && !list.loading }
            #expect(list.error == nil)
            #expect(fake.baselines == 2 * (restart + 1))
        }
        fake.change(40)
        list.invalidate(revision: fake.revision)
        try await waitForList { list.revision == fake.revision && !list.loading }
        #expect(fake.baselines == 8, "after the restarts, a hint is a small read again")
        #expect(list.rows.first { $0.sessionID == "s0" }?.lastText == "round 40")
    }

    /// A hub without `sessions_list` (no hints, whole lists over the socket) keeps the one no-query read.
    @Test func aHubWithoutPagingKeepsTheNoQueryCompleteList() async throws {
        let fake = CompleteHub(count: 3)
        var client = fake.client
        client.sessionList = false
        let page = try await client.sessionListPage(SessionListQuery(legacy: true, state: "working", text: "x"))
        #expect(!page.isPaged && page.sessions.count == 3 && fake.legacy == 1)
    }
}
