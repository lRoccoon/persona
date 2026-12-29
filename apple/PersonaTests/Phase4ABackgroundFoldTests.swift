import Foundation
import PersonaKit
import PersonaModuleAPI
import PersonaWire
import Testing
@testable import Persona

/// Phase 4A Apple client contract: server background fold decoding (`scope`/`rounds`/`categories`), `fold_background=1`
/// list reads, unified heterogeneous background grouping, settled approval collapse, fail-visible boundaries, lazy
/// range expansion in session memory, and the bounded continuous history window cache.
@MainActor
struct Phase4ABackgroundFoldTests {
    private let key = SessionKey(machineID: "box", sessionID: "s1")
    private let path = "/api/v1/sessions/box/s1/items"

    // MARK: Fixtures

    private func item(_ seq: Int, role: String = "assistant", kind: ItemKind = .text, text: String = "Synthetic answer") -> Item {
        Item(id: "s\(seq)#0", seq: seq, role: role, kind: kind, text: text)
    }

    private func narration(_ seq: Int) -> Item {
        var value = item(seq, text: "Checking synthetic evidence")
        value.narration = true
        return value
    }

    private func relayed(_ seq: Int, text: String = "Synthetic relay", ownerQuoted: Bool = false) -> Item {
        var value = item(seq, role: "user", text: text)
        value.source = .object(["kind": .string("conversation"), "conversation_id": .string("side-1"),
                                "title": .string("Side chat"), "owner_quoted": .bool(ownerQuoted)])
        return value
    }

    private func scheduled(_ seq: Int, state: String = "daily") -> Item {
        var value = item(seq, role: "user", text: "Synthetic scheduled prompt")
        value.injected = Injected(kind: "followup", state: state, title: "Morning brief", line: "Scheduled task started",
                                  detail: "Synthetic detail")
        return value
    }

    private func inboxNotice(_ seq: Int) -> Item {
        var value = item(seq, role: "user", text: "Inbox auto-forward fallback for task \"Release review\" (release-task)")
        value.source = .object(["kind": .string("notice"), "title": .string("Task Release review")])
        return value
    }

    private func toolUse(_ seq: Int, _ name: String, input: JSONValue? = nil, id: String? = nil) -> Item {
        var value = item(seq, kind: .toolUse, text: "")
        value.toolName = name
        value.toolUseID = id ?? "call-\(seq)"
        value.toolInput = input
        return value
    }

    private func toolResult(_ seq: Int, of use: Item, text: String = "{}", error: Bool = false, id: String? = nil) -> Item {
        var value = item(seq, role: "user", kind: .toolResult, text: text)
        value.toolUseID = use.toolUseID
        value.isError = error
        if let id { value.id = id }
        return value
    }

    private func backgroundFold(_ seq: Int, through: Int, rounds: Int? = nil, categories: [FoldCategoryCount]? = nil,
                                id: String? = nil) -> Item {
        let fold = Fold(items: 6, tools: 1, thoughts: 0, throughSeq: through, throughID: "\(through)#0",
                        scope: "background", rounds: rounds, categories: categories)
        return Item(id: id ?? "bg:\(seq)#0", seq: seq, role: "assistant", kind: .fold, fold: fold)
    }

    private func askUserRound(_ seq: Int, interactionID: String = "ix-done", withResult: Bool = true) -> [Item] {
        let use = toolUse(seq, "mcp__persona__ask_user", input: .object(["questions": .array([])]), id: "ask-\(seq)")
        guard withResult else { return [use] }
        return [use, toolResult(seq + 1, of: use, text: #"{"interaction_id":"\#(interactionID)"}"#)]
    }

    private func renderLines(_ items: [Item], main: Bool = true, background: Bool = true,
                       pending: BackgroundFoldPending? = nil, open: Set<String> = [],
                       states: [String: BackgroundFoldLoadState] = [:], live: Bool = false,
                       detach: Bool = false) -> [ChatLine] {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let liveID: String? = live ? blocks.last.flatMap { if case .turn(let turn) = $0 { turn.id } else { nil } } : nil
        return ChatLines(openWork: [], foldSupervision: true, foldBackground: background, main: main,
                         detachBackground: detach, openSupervision: open, active: live,
                         activePending: pending, backgroundFoldStates: states)
            .build(blocks, live: liveID)
    }

    private func turns(_ items: [Item]) -> [Turn] {
        ChatStore.rebuild(items, settled: nil).blocks.compactMap {
            if case .turn(let turn) = $0 { return turn } else { return nil }
        }
    }

    private func supervisionInput(_ seq: Int, queued: Bool? = nil, id: String? = nil) -> Item {
        var value = item(seq, role: "user", text: "Background supervision")
        value.id = id ?? "sup\(seq)#0"
        value.queued = queued
        value.source = .object(["kind": .string("supervision")])
        return value
    }

    private func ownerInput(_ seq: Int, _ text: String = "Please inspect this",
                            id: String? = nil, clientMessageID: String? = nil) -> Item {
        var value = item(seq, role: "user", text: text)
        value.id = id ?? "owner-\(seq)#0"
        value.clientMsgID = clientMessageID
        return value
    }

    private func ownerImage(_ seq: Int, id: String, clientMessageID: String? = nil) -> Item {
        var value = item(seq, role: "user", kind: .image, text: "")
        value.id = id
        value.clientMsgID = clientMessageID
        value.image = ImagePayload(mime: "image/png", data: "")
        return value
    }

    /// An owner-quoted relayed text part: non-empty provenance that stays an owner record (`owner_quoted`) while
    /// carrying no client message id or relay id of its own.
    private func provenancedOwnerInput(_ seq: Int, id: String, text: String = "Quoted relayed request",
                                       conversationID: String = "side-1") -> Item {
        var value = item(seq, role: "user", text: text)
        value.id = id
        value.source = .object(["kind": .string("conversation"),
                                "conversation_id": .string(conversationID),
                                "title": .string("Side chat"),
                                "owner_quoted": .bool(true)])
        return value
    }

    /// The standard unanswered-turn tail: tool activity, mid-turn supervision, then the owner-facing answer.
    private func supervisionTail(_ readSeq: Int = 2) -> [Item] {
        let use = toolUse(readSeq, "Read", id: "read-\(readSeq)")
        return [use, toolResult(readSeq + 1, of: use),
                supervisionInput(readSeq + 2), ownerAnswer(readSeq + 3)]
    }

    private func userInputIDs(_ turn: Turn) -> [String] {
        turn.users.compactMap { $0.userInput?.id }
    }

    private func ownerAnswer(_ seq: Int, id: String? = nil) -> Item {
        var value = item(seq, text: "The owner-facing answer")
        value.id = id ?? "answer-\(seq)#0"
        return value
    }

    private func topLevelRowIDs(_ lines: [ChatLine]) -> Set<String> {
        Set(lines.compactMap { line in
            if case .row(let row) = line.content { return row.id }
            return nil
        })
    }

    private func supervisionRoundIDs(_ lines: [ChatLine]) -> [String] {
        lines.flatMap { line -> [String] in
            switch line.content {
            case .supervision(let id, _, _, _):
                return [id]
            case .backgroundGroup(_, let members, _, _):
                return members.compactMap { member in
                    guard case .round(let round) = member,
                          case .supervision(let id, _, _, _) = round.content else { return nil }
                    return id
                }
            default:
                return []
            }
        }
    }

    private func foldContains(_ itemID: String, in lines: [ChatLine]) -> Bool {
        lines.contains { line in
            switch line.content {
            case .supervision(_, let trace, _, _):
                return trace.contains { $0.id == itemID }
            case .backgroundGroup(_, let members, _, _):
                return members.contains { member in
                    guard case .round(let round) = member,
                          case .supervision(_, let trace, _, _) = round.content else { return false }
                    return trace.contains { $0.id == itemID }
                }
            default:
                return false
            }
        }
    }

    private func group(_ lines: [ChatLine]) -> (line: ChatLine, members: [BackgroundFoldMember], summary: BackgroundFoldSummary)? {
        for line in lines {
            if case .backgroundGroup(_, let members, _, let summary) = line.content { return (line, members, summary) }
        }
        return nil
    }

    // MARK: 1. Wire model and API

    @Test func foldDecodesOptionalScopeRoundsCategoriesAndDefaultsOldHubsToWork() throws {
        let raw = #"{"id":"bg:10#0","seq":10,"role":"assistant","kind":"fold","fold":{"items":6,"tools":1,"thoughts":0,"through_seq":15,"through_id":"15#0","scope":"background","rounds":3,"categories":[{"kind":"patrol","count":2},{"kind":"future_category","count":1}]}}"#
        let decoded = try JSON.decoder.decode(Item.self, from: Data(raw.utf8))
        let fold = try #require(decoded.fold)
        #expect(fold.foldScope == .background && fold.isBackground)
        #expect(fold.rounds == 3 && fold.roundCount == 3)
        #expect(fold.categories?.map(\.kind) == ["patrol", "future_category"])
        #expect(fold.categories?.map(\.count) == [2, 1])
        #expect(BackgroundFoldCategory(kind: "future_category") == .notice)
        #expect(try JSON.decoder.decode(Item.self, from: JSON.encoder.encode(decoded)) == decoded)

        let old = try JSON.decoder.decode(Item.self, from: Data(#"{"id":"f:1#0","seq":1,"role":"assistant","kind":"fold","fold":{"items":4,"tools":2,"thoughts":1,"through_seq":4,"through_id":"4#0"}}"#.utf8))
        let oldFold = try #require(old.fold)
        #expect(oldFold.scope == nil && oldFold.foldScope == .work && !oldFold.isBackground)
        #expect(oldFold.rounds == nil && oldFold.categories == nil && oldFold.roundCount == 1)

        let futureScope = Fold(items: 1, tools: 1, thoughts: 0, throughSeq: 2, throughID: "2#0", scope: "future-scope")
        #expect(futureScope.foldScope == .unknown("future-scope") && !futureScope.isBackground)
        let categoryOnly = Fold(items: 1, tools: 1, thoughts: 0, throughSeq: 2, throughID: "2#0", scope: "background",
                                categories: [FoldCategoryCount(kind: "patrol", count: 2), FoldCategoryCount(kind: "notice", count: 1)])
        #expect(categoryOnly.roundCount == 3)
    }

    @Test func listReadsAttachFoldBackgroundOnlyForDefaultFoldedTurnsAndBeforeSeq() async throws {
        let hub = FakeHub()
        hub.on("GET", path, json: #"{"items":[],"has_more":true,"history":"h1","to_seq":5}"#)
        let api = hub.client
        _ = try await api.items(key, beforeSeq: nil, foldBackground: true)
        var request = try #require(hub.sent("GET", path).last)
        #expect(request.query["fold_background"] == "1" && request.query["fold_work"] == "1" && request.query["turns"] == "2")

        _ = try await api.items(key, beforeSeq: 20, foldBackground: true)
        request = try #require(hub.sent("GET", path).last)
        #expect(request.query["fold_background"] == "1" && request.query["before_seq"] == "20")

        _ = try await api.items(key, beforeSeq: nil)
        request = try #require(hub.sent("GET", path).last)
        #expect(request.query["fold_background"] == nil)

        hub.on("GET", path, json: #"{"items":[],"more_after":false,"history":"h1","from_seq":5,"to_seq":5}"#)
        _ = try await api.items(key, afterSeq: 5)
        request = try #require(hub.sent("GET", path).last)
        #expect(request.query["after_seq"] == "5" && request.query["fold_background"] == nil)
    }

    @Test func requestsBackgroundFoldsGatesMainAndLeaderConversationsOnTheSwitch() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "bg-gate-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let hub = FakeHub()
        let mainPath = "/api/v1/sessions/box/main/items"
        for route in [path, mainPath] {
            hub.on("GET", route, json: #"{"items":[{"id":"s1#0","seq":1,"role":"assistant","kind":"text","text":"Hi"}],"has_more":false,"history":"h1","to_seq":1}"#)
        }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        func state(_ folded: Bool) -> APIClient.AssistantState {
            let json = """
            {"machine_id":"box","launcher":"claude","cwd":"/a","main":"main","leaders":["lead"],"main_background_folded":\(folded),
             "conversations":[
               {"machine_id":"box","session_id":"main","title":"Main","cwd":"/a","status":"idle","state":"idle","assistant":true,"launcher":"claude"},
               {"machine_id":"box","session_id":"lead","title":"Lead","cwd":"/a","status":"idle","state":"idle","assistant":true,"launcher":"claude"},
               {"machine_id":"box","session_id":"side","title":"Side","cwd":"/a","status":"idle","state":"idle","assistant":true,"launcher":"claude"}
             ]}
            """
            return try! JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        }
        let mainKey = SessionKey(machineID: "box", sessionID: "main")
        let leadKey = SessionKey(machineID: "box", sessionID: "lead")
        let sideKey = SessionKey(machineID: "box", sessionID: "side")
        model.assistantSettingsSaved(state(true))
        #expect(model.requestsBackgroundFolds(mainKey))
        #expect(model.requestsBackgroundFolds(leadKey))
        #expect(!model.requestsBackgroundFolds(sideKey))
        await model.loadInitial(mainKey)
        let request = try #require(hub.sent("GET", mainPath).last)
        #expect(request.query["fold_background"] == "1" && request.query["turns"] == "2")

        model.assistantSettingsSaved(state(false))
        #expect(!model.requestsBackgroundFolds(mainKey))
        #expect(!model.requestsBackgroundFolds(leadKey))
    }

    @Test func backgroundFoldPageUsesRangeQueryWithoutFoldBackgroundAndContinuesWithMore() async throws {
        let hub = FakeHub()
        let fold = backgroundFold(10, through: 15, rounds: 2, categories: [FoldCategoryCount(kind: "patrol", count: 2)])
        let nested = backgroundFold(11, through: 12, rounds: 1, categories: [FoldCategoryCount(kind: "notice", count: 1)])
        let encoded = try JSONEncoder().encode([item(10, role: "user", text: "Patrol"), nested])
        let json = #"{"items":\#(String(decoding: encoded, as: UTF8.self)),"more":true,"to_seq":12,"history":"h1"}"#
        hub.on("GET", path, json: json)
        let first = try await hub.client.backgroundFoldPage(key, fold: fold)
        var request = try #require(hub.sent("GET", path).last)
        #expect(request.query["from_seq"] == "10" && request.query["through_seq"] == "15")
        #expect(request.query["fold_work"] == "1" && request.query["lazy_images"] == "1")
        #expect(request.query["fold_background"] == nil)
        #expect(first.items.map(\.id) == ["s10#0"])
        #expect(first.more && first.nextFrom == 12)

        hub.on("GET", path, json: #"{"items":[{"id":"s12#0","seq":12,"role":"assistant","kind":"text","text":"Detail"}],"more":false,"to_seq":15,"history":"h1"}"#)
        let second = try await hub.client.backgroundFoldPage(key, fold: fold, continueFrom: 12)
        request = try #require(hub.sent("GET", path).last)
        #expect(request.query["from_seq"] == "12" && request.query["fold_background"] == nil)
        #expect(second.items.map(\.id) == ["s12#0"] && !second.more && second.nextFrom == nil)
    }

    // MARK: 2. Unified heterogeneous folding and fail-visible boundaries

    @Test func heterogeneousBackgroundActivityCoalescesIntoOneSummaryRowAndExpands() throws {
        let detailUser = item(21, role: "user", text: "Patrol detail")
        let detailAnswer = item(22, text: "Detail answer")
        let fold = backgroundFold(5, through: 9, rounds: 3, categories: [FoldCategoryCount(kind: "patrol", count: 2),
                                                                         FoldCategoryCount(kind: "future_category", count: 1)])
        let owner = item(15, role: "user", text: "A real owner request")
        var owned = owner
        owned.clientMsgID = "owner-1"
        let items: [Item] = [
            relayed(1), narration(2),
            scheduled(3), narration(4),
            fold,
            inboxNotice(10),
            relayed(11),
        ] + askUserRound(12) + [
            owned, item(16, text: "Owner reply"),
            scheduled(17), narration(18),
        ]
        let rendered = renderLines(items)
        let groups = rendered.compactMap { line -> BackgroundFoldSummary? in
            if case .backgroundGroup(_, _, _, let summary) = line.content { return summary }
            return nil
        }
        #expect(groups.count == 2, "background activity before and after the owner exchange forms separate groups")
        let first = try #require(group(rendered))
        #expect(first.summary.total == 7)
        let counts = Dictionary(uniqueKeysWithValues: first.summary.parts.map { ($0.category, $0.count) })
        #expect(counts[.conversation] == 1 && counts[.patrol] == 3 && counts[.notice] == 2 && counts[.settledApproval] == 1)
        #expect(first.summary.title.contains(BackgroundFoldCategory.settledApproval.title))
        #expect(rendered.contains { if case .row(.user(let item)) = $0.content { item.id == owned.id } else { false } })

        // Collapsed: detail items are not rendered; expanded with session-memory details: they are.
        #expect(!rendered.contains { $0.holds(detailUser.id) })
        let loaded = ExpandedBackgroundFold(items: [detailUser, detailAnswer], more: true, nextFrom: 8)
        let opened = renderLines(items, open: [first.line.id], states: [fold.id: .loaded(loaded)])
        #expect(opened.contains { $0.holds(detailUser.id) })
        #expect(opened.contains { $0.holds(detailAnswer.id) })
        let more = try #require(opened.first { line in
            if case .backgroundFoldStatus(let id, _, let notice) = line.content {
                return id == fold.id + "-more" && notice == .more(nextFrom: 8)
            }
            return false
        })
        _ = more
    }

    @Test func settledApprovalCollapsesWhileActiveCardsStayExpanded() throws {
        let items = [relayed(1)] + askUserRound(2, interactionID: "ix-99") + [narration(4)]
        let settled = renderLines(items)
        let settledFold = try #require(group(settled))
        #expect(settledFold.summary.parts.contains { $0.category == .settledApproval && $0.count == 1 })

        for pending in [BackgroundFoldPending(interactionIDs: ["ix-99"]), BackgroundFoldPending(toolUseIDs: ["ask-2"])] {
            let active = renderLines(items, pending: pending)
            #expect(group(active) == nil)
            #expect(active.contains { if case .row(.user) = $0.content { true } else { false } })
        }

        // task_plan: an open plan id stays visible; once started/dismissed it collapses as settled_approval.
        let plan = toolUse(6, "mcp__persona__task_plan", input: .object(["tasks": .array([])]), id: "plan-call")
        let planReceipt = toolResult(7, of: plan, text: #"{"plan_id":"plan-open-1"}"#)
        let planItems = [relayed(5), plan, planReceipt]
        let activePlan = renderLines(planItems, pending: BackgroundFoldPending(planIDs: ["plan-open-1"]))
        #expect(group(activePlan) == nil)
        #expect(activePlan.contains { if case .row(.user) = $0.content { true } else { false } })
        let settledPlan = try #require(group(renderLines(planItems)))
        #expect(settledPlan.summary.parts.contains { $0.category == .settledApproval })
    }

    @Test func failVisibleSignalsAndLiveTailNeverCollapse() throws {
        // Active ask_user without a receipt.
        let waiting = renderLines([relayed(1)] + askUserRound(2, withResult: false))
        #expect(group(waiting) == nil)
        #expect(waiting.contains { if case .row(.user) = $0.content { true } else { false } })

        // urgent_call.
        let urgent = toolUse(2, "mcp__persona__urgent_call", input: .object(["title": .string("Disk full")]), id: "urgent")
        let urgentLines = renderLines([relayed(1), urgent, toolResult(3, of: urgent, text: "{}")])
        #expect(group(urgentLines) == nil)

        // Terminal refusal, interrupt and API error notices.
        for notice in [
            { () -> Item in var v = item(2, kind: .notice, text: "Refused"); v.modelRefusal = ModelRefusal(subtype: "model_refusal", category: "safety", text: "refused"); return v }(),
            item(2, kind: .notice, text: "Interrupted"),
            item(2, kind: .notice, text: "API Error: 503 Service Unavailable"),
        ] {
            let shown = renderLines([relayed(1), notice])
            #expect(group(shown) == nil)
            #expect(shown.contains { if case .row(.user) = $0.content { true } else { false } })
        }
        // Retrying banner is not terminal: still folds.
        #expect(group(renderLines([relayed(1), item(2, kind: .notice, text: "API Error: 503 Service Unavailable（正在重试）")])) != nil)

        // Owner-quoted source stays visible.
        let quoted = renderLines([relayed(1, ownerQuoted: true), narration(2)])
        #expect(group(quoted) == nil)

        // Running live tail round stays expanded.
        let running = renderLines([relayed(1), item(2, text: "Working on it.")], live: true)
        #expect(group(running) == nil)
        #expect(running.contains { if case .row(.assistant(let answer)) = $0.content { answer.id == "s2#0" } else { false } })
    }

    // MARK: #38510 mid-turn supervision and multipart owner input grouping

    @Test(arguments: [false, true])
    func midTurnSupervisionKeepsOwnerAnswerForeground(queued: Bool) throws {
        let use = toolUse(2, "Read", id: "read-2")
        let result = toolResult(3, of: use)
        let supervision = supervisionInput(4, queued: queued)
        let answer = ownerAnswer(5, id: "answer-5#0")
        let items = [ownerInput(1), use, result, supervision, answer]

        let built = turns(items)
        #expect(built.count == 1)
        #expect(built.first?.continued == [supervision.id])

        for detach in [false, true] {
            let lines = renderLines(items, detach: detach)
            #expect(topLevelRowIDs(lines).contains(answer.id))
            #expect(!foldContains(answer.id, in: lines))
        }
    }

    @Test func multipartOwnerInputsStayInOneExchangeAcrossTaggedOrder() throws {
        let variants: [(String, [Item])] = [
            ("tagged text then image", [
                ownerInput(1, id: "u1#0", clientMessageID: "owner-1"),
                ownerImage(1, id: "u1#1", clientMessageID: "owner-1"),
                ownerImage(1, id: "u1#2", clientMessageID: "owner-1"),
            ]),
            ("image then tagged text", [
                ownerImage(1, id: "u1#0"),
                ownerInput(1, id: "u1#1", clientMessageID: "owner-1"),
            ]),
            ("untagged text parts", [
                ownerInput(1, "First question", id: "u1#0"),
                ownerInput(1, "Second part", id: "u1#1"),
            ]),
        ]

        for (name, ownerItems) in variants {
            let use = toolUse(2, "Read", id: "read-2")
            let result = toolResult(3, of: use)
            let supervision = supervisionInput(4)
            let answer = ownerAnswer(5)
            let items = ownerItems + [use, result, supervision, answer]

            let built = turns(items)
            #expect(built.count == 1, "\(name): one owner exchange")
            #expect(built.first?.continued == [supervision.id], "\(name): supervision continues it")
            let lines = renderLines(items, detach: true)
            #expect(topLevelRowIDs(lines).contains(answer.id), "\(name): answer stays visible")
            #expect(!foldContains(answer.id, in: lines), "\(name): answer is not folded")
        }
    }

    @Test func incompatibleOwnerRecordsStartSeparateExchanges() throws {
        let variants: [(String, [Item])] = [
            ("different client message ids", [
                ownerInput(1, id: "u1#0", clientMessageID: "owner-1"),
                ownerInput(1, "Second send", id: "u1#1", clientMessageID: "owner-2"),
            ]),
            ("different entry prefixes", [
                ownerInput(1, id: "entry-a#0", clientMessageID: "owner-1"),
                ownerImage(1, id: "entry-b#0", clientMessageID: "owner-1"),
            ]),
            ("different sequence numbers", [
                ownerInput(1, id: "u1#0"),
                ownerInput(2, "Second send", id: "u1#1"),
            ]),
            ("tagged text followed by untagged text", [
                ownerInput(1, id: "u1#0", clientMessageID: "owner-1"),
                ownerInput(1, "Second send", id: "u1#1"),
            ]),
        ]

        for (name, ownerItems) in variants {
            let use = toolUse(3, "Read", id: "read-3")
            let result = toolResult(4, of: use)
            let supervision = supervisionInput(5)
            let answer = ownerAnswer(6)
            let items = ownerItems + [use, result, supervision, answer]

            let built = turns(items)
            #expect(built.count == 2, "\(name): distinct sends are separate turns")
            #expect(built.last?.continued == [supervision.id],
                    "\(name): the latest unanswered send owns the continuation")
            let lines = renderLines(items, detach: true)
            #expect(topLevelRowIDs(lines).contains(answer.id), "\(name): owner answer stays visible")
        }
    }

    @Test func matchingProvenanceOnAdjacentTextPartsKeepsOneTurn() throws {
        // Two text parts of one input record (same seq and entry prefix) carry the same non-empty source and have no
        // client message id or distinguishing relay id. The server (read.go) and Android keep them in one group.
        let parts = [
            provenancedOwnerInput(1, id: "prov-1#0", text: "First quoted part"),
            provenancedOwnerInput(1, id: "prov-1#1", text: "Second quoted part"),
        ]
        let built = turns(parts + supervisionTail())

        #expect(built.count == 1, "matching provenance continuations are one owner exchange")
        let ids = userInputIDs(try #require(built.first))
        #expect(ids.starts(with: ["prov-1#0", "prov-1#1"]), "both text parts stay in the same turn")
    }

    @Test func provenanceBoundariesSplitOrAcceptAdjacentParts() throws {
        let splitCases: [(String, [Item])] = [
            ("different message sources", [
                provenancedOwnerInput(1, id: "prov-1#0", conversationID: "side-1"),
                provenancedOwnerInput(1, id: "prov-1#1", conversationID: "side-2"),
            ]),
            ("sourced text followed by unsourced text", [
                provenancedOwnerInput(1, id: "prov-1#0"),
                ownerInput(1, "Plain continuation", id: "prov-1#1"),
            ]),
        ]
        for (name, parts) in splitCases {
            let built = turns(parts + supervisionTail())
            #expect(built.count == 2, "\(name): distinct provenance starts a separate turn")
            let first = userInputIDs(try #require(built.first))
            let last = userInputIDs(try #require(built.last))
            #expect(first.contains("prov-1#0") && !first.contains("prov-1#1"),
                    "\(name): first part opens the earlier turn")
            #expect(last.contains("prov-1#1"), "\(name): second part opens the later turn")
        }

        // A sourced text part may still be continued by a source-less image: only the tagged/untagged text boundary
        // rejects an extra text send, matching the server's image-only fallback.
        let imageParts = [
            provenancedOwnerInput(1, id: "prov-1#0"),
            ownerImage(1, id: "prov-1#1"),
        ]
        let imageTurns = turns(imageParts + supervisionTail())
        #expect(imageTurns.count == 1, "sourced text followed by an unsourced image stays in one turn")
        let imageIDs = userInputIDs(try #require(imageTurns.first))
        #expect(imageIDs.starts(with: ["prov-1#0", "prov-1#1"]), "text and image parts share the turn")
    }

    @Test func pureSupervisionRoundKeepsItsExistingFold() throws {
        let supervision = supervisionInput(1)
        let use = toolUse(2, "Read", id: "read-2")
        let result = toolResult(3, of: use)
        let progress = narration(4)

        let lines = renderLines([supervision, use, result, progress])
        #expect(supervisionRoundIDs(lines) == ["sv-\(supervision.id)"])
        #expect(foldContains(progress.id, in: lines))
        #expect(!topLevelRowIDs(lines).contains(progress.id))
    }

    @Test func supervisionAfterAnOwnerAnswerStartsANewFoldedRound() throws {
        let owner = ownerInput(1)
        let answer = ownerAnswer(2, id: "answer-2#0")
        let supervision = supervisionInput(3)
        let use = toolUse(4, "Read", id: "read-4")
        let result = toolResult(5, of: use)
        let progress = narration(6)

        let items = [owner, answer, supervision, use, result, progress]
        #expect(turns(items).count == 2)
        let lines = renderLines(items)
        #expect(topLevelRowIDs(lines).contains(owner.id))
        #expect(topLevelRowIDs(lines).contains(answer.id))
        #expect(supervisionRoundIDs(lines) == ["sv-\(supervision.id)"])
        #expect(foldContains(progress.id, in: lines))
    }

    @Test func formalSupervisionReplyFoldsOnlyWhenBackgroundIsDetached() throws {
        let supervision = supervisionInput(1)
        let use = toolUse(2, "Read", id: "read-2")
        let result = toolResult(3, of: use)
        let answer = ownerAnswer(4, id: "answer-4#0")
        let items = [supervision, use, result, answer]

        let timeline = renderLines(items)
        #expect(topLevelRowIDs(timeline).contains(answer.id))
        #expect(supervisionRoundIDs(timeline).isEmpty)

        let detached = renderLines(items, detach: true)
        #expect(supervisionRoundIDs(detached) == ["sv-\(supervision.id)"])
        #expect(foldContains(answer.id, in: detached))
    }

    // MARK: 3. Lazy expansion, session-memory cache and continuous history cache

    @Test func lazyExpansionFetchesRangeContinuesAndCachesInSessionMemoryOnly() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "bg-lazy-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let hub = FakeHub()
        var requests: [LocalRequest] = []
        hub.on("GET", path) { request in
            requests.append(request)
            let from = request.query["from_seq"] ?? ""
            if request.query["fold_work"] == "1", from == "10" {
                return Data(#"{"items":[{"id":"s10#0","seq":10,"role":"user","kind":"text","text":"Detail 10"},{"id":"bg:11#0","seq":11,"role":"assistant","kind":"fold","fold":{"items":2,"tools":1,"thoughts":0,"through_seq":12,"through_id":"12#0","scope":"background","rounds":1}}],"more":true,"to_seq":11,"history":"h1"}"#.utf8)
            }
            if request.query["fold_work"] == "1", from == "12" {
                return Data(#"{"items":[{"id":"s12#0","seq":12,"role":"assistant","kind":"text","text":"Detail 12"},{"id":"s15#0","seq":15,"role":"assistant","kind":"text","text":"Detail 15"}],"more":false,"to_seq":15,"history":"h1"}"#.utf8)
            }
            if request.query["through_seq"] == "14" {
                return Data(#"{"items":[{"id":"w13#0","seq":13,"role":"assistant","kind":"tool_use","tool_use_id":"c13","tool_name":"Read","tool_input":{"file_path":"/tmp/a"}},{"id":"w14#0","seq":14,"role":"user","kind":"tool_result","tool_use_id":"c13","text":"ok"}],"history":"h1"}"#.utf8)
            }
            return Data(#"{"items":[],"more":false}"#.utf8)
        }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        let store = model.chat(key)
        let fold = backgroundFold(10, through: 15, rounds: 3,
                                  categories: [FoldCategoryCount(kind: "patrol", count: 2), FoldCategoryCount(kind: "notice", count: 1)])
        _ = store.apply([fold], span: ItemSpan(history: "h1", from: nil, to: 15), backlog: true, hasMore: true)

        let firstValue = await model.expandBackgroundFold(key, fold)
        let first = try #require(firstValue)
        #expect(first.items.map(\.id) == ["s10#0"]) // nested background placeholder is filtered out
        #expect(first.more && first.nextFrom == 12)
        #expect(requests.last?.query["from_seq"] == "10" && requests.last?.query["through_seq"] == "15")
        #expect(requests.last?.query["fold_work"] == "1" && requests.last?.query["lazy_images"] == "1")
        #expect(requests.last?.query["fold_background"] == nil)
        #expect(store.loadedBackgroundFold(fold.id)?.items.map(\.id) == ["s10#0"])

        let countBefore = requests.count
        let cachedValue = await model.expandBackgroundFold(key, fold)
        let cached = try #require(cachedValue)
        #expect(cached.items.map(\.id) == ["s10#0"] && requests.count == countBefore)

        let continuedValue = await model.expandBackgroundFold(key, fold, continueFrom: 12)
        let continued = try #require(continuedValue)
        #expect(requests.last?.query["from_seq"] == "12" && requests.last?.query["fold_background"] == nil)
        #expect(continued.items.map(\.id) == ["s10#0", "s12#0", "s15#0"])
        #expect(!continued.more && continued.nextFrom == nil)

        // Inner work fold expansion stays in the parent background fold's session cache.
        let inner = Fold(items: 2, tools: 1, thoughts: 0, throughSeq: 14, throughID: "14#0")
        let innerFold = Item(id: "wfold:13#0", seq: 13, role: "assistant", kind: .fold, fold: inner)
        store.applyBackgroundFoldPage(fold.id, page: ExpandedBackgroundFold(items: [item(10, role: "user", text: "Detail 10"), innerFold], more: false, nextFrom: nil), continuation: false)
        let expandedInner = await model.expandBackgroundInnerFold(key, parentID: fold.id, fold: innerFold)
        #expect(expandedInner)
        #expect(requests.last?.query["through_seq"] == "14" && requests.last?.query["fold_background"] == nil)
        let innerItems = store.loadedBackgroundFold(fold.id)?.items.map(\.id) ?? []
        #expect(innerItems.contains("w13#0") && innerItems.contains("w14#0"))
        #expect(!innerItems.contains(innerFold.id))

        // Persistent chat cache never receives the lazily expanded detail items.
        store.flushCache()
        await CacheWrites.drain()
        let persisted = ChatCache.load(key, in: folder)?.items ?? []
        #expect(persisted.contains { $0.id == fold.id })
        #expect(!persisted.contains { $0.id == "s10#0" || $0.id == "s12#0" || $0.id == "w13#0" })
    }

    @Test func cachedContinuousWindowReopensAndSyncsOnlyAfterSeq() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "bg-cache-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let first = item(1, role: "user", text: "Old question")
        let second = item(2, text: "Old answer")
        let third = item(3, role: "user", text: "New question")
        ChatCache.save(key, items: [first, second], hasMore: true, history: "h1", covered: 2, in: folder)

        let hub = FakeHub()
        hub.on("GET", path, json: #"{"items":[{"id":"s3#0","seq":3,"role":"user","kind":"text","text":"New question"}],"more_after":false,"history":"h1","from_seq":2,"to_seq":3}"#)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        let store = model.chat(key)
        await store.waitForCachedHistoryLoad()
        #expect(store.items == [first, second] && store.covered == 2)

        await model.loadInitial(key)
        let requests = hub.sent("GET", path)
        #expect(requests.count == 1)
        #expect(requests.first?.query["after_seq"] == "2")
        #expect(requests.first?.query["fold_background"] == nil && requests.first?.query["turns"] == nil)
        #expect(store.items.map(\.id) == [first.id, second.id, third.id])
        #expect(store.covered == 3 && store.anchored && store.loadedOnce)
    }

    @Test func continuousTailWindowKeepsEarlierPagesAndTrimsOnlyOldestWithHasMore() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "bg-window-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let store = ChatStore(key: key, cacheFolder: folder)
        let latest = [item(5, role: "user", text: "Latest question"), item(6, text: "Latest answer")]
        store.apply(latest, span: ItemSpan(history: "h1", from: nil, to: 6), backlog: true, hasMore: true)
        let older = [item(1, role: "user", text: "Earlier question"), item(2, text: "Earlier answer"),
                     item(3, role: "user", text: "Mid question"), item(4, text: "Mid answer")]
        store.prepend(older, hasMore: false)
        store.flushCache()
        await CacheWrites.drain()
        let cached = try #require(ChatCache.load(key, in: folder))
        #expect(cached.items.map(\.id) == (older + latest).map(\.id))
        #expect(cached.hasMore == false)

        // Over the item budget: only the oldest end is trimmed and hasMore is forced true.
        let many = (1...2001).map { item($0, text: "Line \($0)") }
        let window = ChatCache.continuousWindow(many)
        #expect(window.items.count == ChatCache.maxWindowItems)
        #expect(window.items.first?.seq == 2 && window.items.last?.seq == 2001)
        #expect(window.trimmed)
        ChatCache.queueSave(key, items: many, hasMore: false, history: "h1", covered: 2001, in: folder)
        await CacheWrites.drain()
        let capped = try #require(ChatCache.load(key, in: folder))
        #expect(capped.items.count == ChatCache.maxWindowItems)
        #expect(capped.items.first?.seq == 2 && capped.items.last?.seq == 2001)
        #expect(capped.hasMore)
    }

    @Test func automaticEarlierPagingIsBoundedAgainstFoldedBlankLoops() {
        #expect(ChatView.autoOlderFillAllowed(used: 0, hasMore: true, loading: false))
        #expect(ChatView.autoOlderFillAllowed(used: ChatView.autoOlderPageLimit - 1, hasMore: true, loading: false))
        #expect(!ChatView.autoOlderFillAllowed(used: ChatView.autoOlderPageLimit, hasMore: true, loading: false))
        #expect(!ChatView.autoOlderFillAllowed(used: 0, hasMore: true, loading: true))
        #expect(!ChatView.autoOlderFillAllowed(used: 0, hasMore: false, loading: false))

        let fold = backgroundFold(1, through: 8, rounds: 3, categories: [FoldCategoryCount(kind: "supervision", count: 3)])
        let group = ChatLine.backgroundGroup(
            id: fold.id,
            members: [.serverFold(fold)],
            live: false,
            summary: BackgroundFoldSummary.make(members: [.serverFold(fold)], live: false)
        )
        #expect(ChatView.olderPageTurns(for: [.day(.now), group]) == ChatOlderPagingBudget.foldedBackgroundTurns)
        #expect(ChatView.olderPageTurns(for: [.day(.now), .row(.user(item(1, role: "user", text: "Hello")))]) == ChatOlderPagingBudget.defaultTurns)
    }

    // MARK: 4. Regression fixes for unified background fold state and targets

    @Test func backgroundFoldExpansionNormalizesLazyImagesViewFeedbackAndRefusalText() throws {
        let store = ChatStore(key: key)
        let fold = backgroundFold(1, through: 20, rounds: 1, categories: [FoldCategoryCount(kind: "patrol", count: 1)])

        var lazyImage = item(2, role: "user", kind: .image)
        lazyImage.text = nil
        var image = ImagePayload(mime: "image/png", data: "")
        image.lazy = true
        lazyImage.image = image

        let preview = FoldImage(itemID: "t4#1", toolUseID: "call-4", tool: "Read", source: "read")
        let foldItem = Item(id: "wfold:4#0", seq: 4, role: "assistant", kind: .fold,
                            fold: Fold(items: 2, tools: 1, thoughts: 0, throughSeq: 5, throughID: "5#0", images: [preview]))
        let feedbackOnly = item(6, role: "user", text: "<persona-view-errors>\nThe view failed its check.\n</persona-view-errors>")
        let feedbackMixed = item(7, role: "user", text: "<persona-view-errors>The view failed its check.</persona-view-errors>\nPatrol detail")
        var refusal = item(8, kind: .notice, text: "Synthetic raw refusal record")
        refusal.modelRefusal = ModelRefusal(subtype: "model_refusal", category: "safety", text: "Synthetic refusal explanation")

        store.applyBackgroundFoldPage(fold.id, page: ExpandedBackgroundFold(
            items: [lazyImage, foldItem, feedbackOnly, feedbackMixed, refusal], more: true, nextFrom: 9
        ), continuation: false)
        let first = try #require(store.loadedBackgroundFold(fold.id))
        #expect(first.items.map(\.id) == [lazyImage.id, foldItem.id, feedbackMixed.id, refusal.id])
        let byID = Dictionary(uniqueKeysWithValues: first.items.map { ($0.id, $0) })
        #expect(byID[lazyImage.id]?.image?.ref == ImageRef.make(key, item: lazyImage.id))
        #expect(byID[foldItem.id]?.fold?.images?.map(\.ref) == [ImageRef.make(key, item: "t4#1")])
        #expect(byID[feedbackMixed.id]?.text == "Patrol detail")
        #expect(byID[refusal.id]?.text == "Synthetic refusal explanation")
        #expect(first.more && first.nextFrom == 9)

        // A continuation page takes the same normalization path as the first page.
        var continuedImage = item(10, role: "user", kind: .image)
        continuedImage.id = "continued-image#0"
        continuedImage.text = nil
        var continuedPayload = ImagePayload(mime: "image/png", data: "")
        continuedPayload.lazy = true
        continuedImage.image = continuedPayload
        let continuedFeedback = item(11, role: "user", text: "<persona-view-errors>Another failed view.</persona-view-errors>")
        store.applyBackgroundFoldPage(fold.id, page: ExpandedBackgroundFold(
            items: [continuedImage, continuedFeedback], more: false, nextFrom: nil
        ), continuation: true)
        let combined = try #require(store.loadedBackgroundFold(fold.id))
        #expect(combined.items.map(\.id) == [lazyImage.id, foldItem.id, feedbackMixed.id, refusal.id, continuedImage.id])
        #expect(combined.items.first { $0.id == continuedImage.id }?.image?.ref == ImageRef.make(key, item: continuedImage.id))
        #expect(!combined.items.contains { $0.id == continuedFeedback.id })
    }

    @Test func innerBackgroundFoldExpansionNormalizesItsFetchedWork() throws {
        let store = ChatStore(key: key)
        let parent = backgroundFold(1, through: 20, rounds: 1, categories: [FoldCategoryCount(kind: "patrol", count: 1)])
        let inner = Fold(items: 2, tools: 1, thoughts: 0, throughSeq: 12, throughID: "12#0")
        let innerFold = Item(id: "wfold:11#0", seq: 11, role: "assistant", kind: .fold, fold: inner)
        store.applyBackgroundFoldPage(parent.id, page: ExpandedBackgroundFold(items: [innerFold], more: false, nextFrom: nil), continuation: false)

        var lazyWork = item(11, role: "user", kind: .image)
        lazyWork.id = "inner-image#0"
        lazyWork.text = nil
        var payload = ImagePayload(mime: "image/png", data: "")
        payload.lazy = true
        lazyWork.image = payload
        let mixedFeedback = item(11, role: "user", text: "<persona-view-errors>Work view failed.</persona-view-errors>\nFolded work detail")
        var mixed = mixedFeedback
        mixed.id = "inner-feedback#1"
        var refusal = item(12, kind: .notice, text: "Synthetic raw refusal record")
        refusal.id = "inner-refusal#0"
        refusal.modelRefusal = ModelRefusal(subtype: "model_refusal", category: "rate_limited", text: "Synthetic refusal explanation")
        let outOfRange = item(13, text: "Not part of this fold")

        #expect(store.expandBackgroundFoldInner(parent.id, fold: innerFold, items: [lazyWork, mixed, refusal, outOfRange]))
        let loaded = try #require(store.loadedBackgroundFold(parent.id))
        #expect(loaded.items.map(\.id) == [lazyWork.id, mixed.id, refusal.id])
        let byID = Dictionary(uniqueKeysWithValues: loaded.items.map { ($0.id, $0) })
        #expect(byID[lazyWork.id]?.image?.ref == ImageRef.make(key, item: lazyWork.id))
        #expect(byID[mixed.id]?.text == "Folded work detail")
        #expect(byID[refusal.id]?.text == "Synthetic refusal explanation")
    }

    @Test func secondaryGroupingKeepsExpandedBackgroundGroupStateAcrossFeedMerge() throws {
        var relay = relayed(1)
        relay.ts = Date(timeIntervalSince1970: 100)
        var answer = narration(2)
        answer.ts = Date(timeIntervalSince1970: 101)
        let items = [relay, answer]
        let feed = FeedItem(id: "auto-receipt", conversation: "main", at: Date(timeIntervalSince1970: 50),
                            kind: .routed, ref: "todo-1", body: .object(["from": .string("assistant")]))

        func header(_ lines: [ChatLine]) -> (id: String, members: [BackgroundFoldMember])? {
            for line in lines {
                if case .backgroundGroup(let id, let members, _, _) = line.content { return (id, members) }
            }
            return nil
        }
        func secondary(_ items: [Item], feed: [FeedItem], open: Set<String>) -> [ChatLine] {
            ChatLines.groupBackgroundActivity(ChatLines.mergeFeed(renderLines(items, open: open), feed),
                                              enabled: true, open: open, openAll: false)
        }

        let collapsed = renderLines(items)
        let groupID = try #require(header(collapsed)?.id)
        #expect(collapsed.filter(\.inFoldedRound).isEmpty)

        let opened = renderLines(items, open: [groupID])
        let childIDs = opened.filter(\.inFoldedRound).map(\.id)
        #expect(!childIDs.isEmpty)

        // A pre-inserted automated feed merges into the open group without changing its id or stranding its children.
        let mergedOpen = secondary(items, feed: [feed], open: [groupID])
        let openHeader = try #require(header(mergedOpen))
        #expect(openHeader.id == groupID && openHeader.members.contains { member in
            if case .feed(let item) = member { return item.id == feed.id }
            return false
        })
        #expect(mergedOpen.contains { $0.id == "feed-" + feed.id && $0.inFoldedRound })
        for id in childIDs { #expect(mergedOpen.contains { $0.id == id }) }

        // Collapsing and expanding the same header id stays consistent.
        let mergedClosed = secondary(items, feed: [feed], open: [])
        let closedHeader = try #require(header(mergedClosed))
        #expect(closedHeader.id == groupID)
        #expect(mergedClosed.filter(\.inFoldedRound).isEmpty)

        let mergedReopened = secondary(items, feed: [feed], open: [groupID])
        let reopenedHeader = try #require(header(mergedReopened))
        #expect(reopenedHeader.id == groupID)
        for id in childIDs { #expect(mergedReopened.contains { $0.id == id }) }
    }

    @Test func backgroundGroupChildSessionTargetsAndCallTargetsRecurseOuterGroup() throws {
        let childKey = SessionKey(machineID: "box", sessionID: "child-1")
        let childStepID = ChildSessions.callID(for: childKey)
        let launchCall = ToolCall(use: Item(
            id: "toolu_launch", seq: 1, ts: nil, role: "assistant", kind: .toolUse, text: nil,
            toolUseID: "call-launch-1", toolName: "Agent", toolInput: .object([:]), isError: nil, image: nil
        ))
        let childCall = ToolCall(use: Item(
            id: childStepID, seq: 2, ts: nil, role: "assistant", kind: .toolUse, text: nil,
            toolUseID: nil, toolName: "Child",
            toolInput: .object(["machine_id": .string("box"), "session_id": .string("child-1")]),
            isError: nil, image: nil
        ))
        let work = ChatLine.work(id: "w-1", items: [.step(.call(launchCall)), .step(.call(childCall))],
                                 live: false, start: nil, end: nil)
        let round = ChatLine.supervision(id: "sv-1", lines: [work], live: false)
        let summary = BackgroundFoldSummary.make(members: [.round(round)], live: false)
        let groupLine = ChatLine.backgroundGroup(id: "group-1", members: [.round(round)], live: false, summary: summary)

        let target = try #require(ChildSessionLines.target(of: childKey, in: [groupLine]))
        #expect(target.supervisionID == "group-1")
        #expect(target.groupID == "w-1" && target.stepID == childStepID)
        #expect(target.lineID == "w-1/" + childStepID)
        #expect(ChildSessionLines.target(matching: ChildReveal(key: childKey, token: 1), in: [groupLine]) == target)
        #expect(ChildSessionLines.target(matching: ChildReveal(sessionID: childKey.sessionID, token: 2), in: [groupLine]) == target)
        let direct = try #require(ChildSessionLines.target(of: childKey, in: [round]))
        #expect(direct.supervisionID == "sv-1")

        #expect(ChatLines.hasCallTarget("call-launch-1", in: [groupLine]))
        #expect(!ChatLines.hasCallTarget("missing-call", in: [groupLine]))
    }
    // MARK: 5. Governed background-activity placement leaf (#36137)

    @Test func placementLeafControlsBackgroundFoldWithOldHubFallback() async throws {
        struct Snapshot: Encodable {
            let layout: UIPlacementLayout
            let recommendation: UIPlacementRecommendation
        }
        let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example", managerId: .init("layout"))
        let hello = UIPlacementHello(features: [UIPlacementHello.feature], owner: owner)
        func data(_ visibility: UIPlacementVisibility) throws -> Data {
            let entries = MessageProcessBlock.blocks(on: .iPhone).map { block in
                UIPlacementEntry(id: block.id, binding: .init(hosts: ["web", "ios", "macos", "android", "harmony"]),
                                 visibility: block == .backgroundActivity ? visibility : .pinned)
            }
            let bucket = UIPlacementBucket(scope: .init("global"), regionId: MessageProcessBlock.regionID, entries: entries)
            return try JSONEncoder().encode(Snapshot(
                layout: .init(owner: owner, revision: .init("1"), baseline: [bucket], overrides: []),
                recommendation: .init(digest: "test", baseline: [bucket])
            ))
        }
        let reader = HubLink.placementReader(for: .iPhone)
        #expect(MessageProcessLayout.foldsBackgroundActivity(
            reader.currentProjection(in: MessageProcessBlock.regionID), on: .iPhone) == nil)

        // pinned expands every background round; hidden folds by default.
        await reader.hello(hello) { try data(.pinned) }?.value
        #expect(MessageProcessLayout.foldsBackgroundActivity(
            reader.currentProjection(in: MessageProcessBlock.regionID), on: .iPhone) == false)
        await reader.hello(hello) { try data(.hidden) }?.value
        #expect(MessageProcessLayout.foldsBackgroundActivity(
            reader.currentProjection(in: MessageProcessBlock.regionID), on: .iPhone) == true)

        // A legacy hub never reads placements, so the client falls back to assistant.main_background_folded.
        reader.hello(.init(features: [], owner: nil)) {
            Issue.record("Legacy hubs do not read placements")
            return Data()
        }
        #expect(MessageProcessLayout.foldsBackgroundActivity(
            reader.currentProjection(in: MessageProcessBlock.regionID), on: .iPhone) == nil)
        #expect(AppModel.backgroundFolded(placement: nil, assistant: false) == false)
        #expect(AppModel.backgroundFolded(placement: nil, assistant: nil) == true)
    }

    // MARK: 6. Read-only timeline folding (#37328)

    @Test func timelineFoldClassesQueryAndPaginationAnchorsPreserveIncrementalAndRangeExclusions() async throws {
        let hub = FakeHub()
        let firstPage = """
        {"items":[
          {"id":"bg:10#0","seq":10,"role":"assistant","kind":"fold","fold":{"items":4,"tools":1,"thoughts":0,"through_seq":13,"through_id":"13#0","scope":"background","rounds":1,"categories":[{"kind":"patrol","count":1}]}},
          {"id":"s14#0","seq":14,"role":"user","kind":"text","text":"Owner prompt"},
          {"id":"s15#0","seq":15,"role":"assistant","kind":"text","text":"Owner reply"}
        ],"has_more":true,"history":"h1","to_seq":15,
         "timeline_entries":[
           {"id":"tx:10","class_id":"patrol_followup","eligibility":"movable","anchor":{"source_kind":"transcript","seq":10,"through_seq":13}}
         ]}
        """
        hub.on("GET", path, json: firstPage)
        let api = hub.client

        let initial = try await api.items(key, beforeSeq: nil, foldBackground: false,
                                          timelineMeta: true, foldClasses: "patrol_followup,supervision")
        var req = try #require(hub.sent("GET", path).last)
        #expect(req.query["fold_classes"] == "patrol_followup,supervision")
        #expect(req.query["timeline_meta"] == "1")
        #expect(req.query["fold_background"] == nil)
        #expect(initial.timelineEntries?.count == 1)

        // Pagination anchor uses the server fold's start seq (10) so no items are skipped or duplicated.
        let store = ChatStore(key: SessionKey(machineID: "test", sessionID: UUID().uuidString))
        _ = store.apply(initial.items, span: initial.span, backlog: true, hasMore: initial.hasMore)
        store.recordTimelineEntries(initial.timelineEntries, replace: true)
        let oldestSeq = try #require(store.items.first?.seq)
        #expect(oldestSeq == 10)

        let olderPage = """
        {"items":[{"id":"s8#0","seq":8,"role":"user","kind":"text","text":"Older user"},{"id":"s9#0","seq":9,"role":"assistant","kind":"text","text":"Older reply"}],
         "has_more":false,"history":"h1","to_seq":9,
         "timeline_entries":[{"id":"tx:8","class_id":"protected","eligibility":"locked_outside","lock_reason":"owner_content","anchor":{"source_kind":"transcript","seq":8,"through_seq":9}}]}
        """
        hub.on("GET", path, json: olderPage)
        let older = try await api.items(key, beforeSeq: oldestSeq, turns: 2, foldBackground: false,
                                        timelineMeta: true, foldClasses: "patrol_followup,supervision")
        req = try #require(hub.sent("GET", path).last)
        #expect(req.query["before_seq"] == "10")
        #expect(req.query["fold_classes"] == "patrol_followup,supervision")
        #expect(req.query["timeline_meta"] == "1")
        #expect(req.query["fold_background"] == nil)
        store.prepend(older.items, hasMore: older.hasMore)
        store.recordTimelineEntries(older.timelineEntries)
        #expect(store.timelineEntries.count == 2)

        // All-outside policy sends timeline_meta=1 and omits both fold_classes and fold_background.
        _ = try await api.items(key, beforeSeq: nil, foldBackground: true, timelineMeta: true, foldClasses: "")
        req = try #require(hub.sent("GET", path).last)
        #expect(req.query["timeline_meta"] == "1")
        #expect(req.query["fold_classes"] == nil)
        #expect(req.query["fold_background"] == nil)

        // Incremental after_seq read never attaches fold_classes or fold_background.
        hub.on("GET", path, json: #"{"items":[],"more_after":false,"history":"h1","from_seq":15,"to_seq":15}"#)
        _ = try await api.items(key, afterSeq: 15)
        req = try #require(hub.sent("GET", path).last)
        #expect(req.query["after_seq"] == "15")
        #expect(req.query["fold_classes"] == nil && req.query["fold_background"] == nil)
    }

    @Test func timelinePolicyFoldsOnlyAllowedClassesAndKeepsProtectedFailedPendingIncompleteAndUnknownVisible() throws {
        let bucket = UIPlacementTimelineBucket(
            scope: UIPlacementScope("ios:compact"),
            entries: [
                UIPlacementTimelineEntry(classId: .patrolFollowup, position: .inside),
                UIPlacementTimelineEntry(classId: .conversationRelay, position: .outside),
                UIPlacementTimelineEntry(classId: .todayBriefing, position: .inside),
                UIPlacementTimelineEntry(classId: .modeChange, position: .inside),
                UIPlacementTimelineEntry(classId: .inboxAutoForward, position: .inside),
            ],
            initialDisclosure: .collapsed, grouping: .sameClass, style: .compact
        )
        let policy = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket))

        let patrol = [scheduled(1), narration(2)]
        let patrolMeta = TimelineEntryMeta(
            id: TimelineEntryID("tx:1"), classId: .patrolFollowup, eligibility: .movable,
            anchor: TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 2)
        )
        let uncertifiedPatrol = [scheduled(17), narration(18)] // no timeline_entries metadata -> must stay outside
        let relay = [relayed(3), narration(4)]
        let failedNotice = Item(id: "err#0", seq: 6, role: "assistant", kind: .text, text: "API error", isError: true)
        let failedPatrol = [scheduled(5), failedNotice]
        let pendingRound = [scheduled(7)] + askUserRound(8, interactionID: "ix-live") + [narration(10)]
        let lockedMeta = TimelineEntryMeta(
            id: TimelineEntryID("tx:11"), classId: .patrolFollowup, eligibility: .lockedOutside,
            lockReason: .unconfirmed, anchor: TimelineAnchor(sourceKind: .transcript, seq: 11, throughSeq: 12)
        )
        let unconfirmedPatrol = [scheduled(11), narration(12)]
        let unknownMeta = TimelineEntryMeta(
            id: TimelineEntryID("tx:13"), classId: .unknown("future_class"), eligibility: .movable,
            anchor: TimelineAnchor(sourceKind: .transcript, seq: 13, throughSeq: 14)
        )
        let unknownPatrol = [scheduled(13), narration(14)]
        let liveTail = [scheduled(15), narration(16)]

        let items = patrol + relay + failedPatrol + pendingRound + unconfirmedPatrol + unknownPatrol + liveTail + uncertifiedPatrol
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let liveID = blocks.first(where: {
            if case .turn(let turn) = $0 { return turn.ordered.contains { $0.id == "s15#0" } }
            return false
        }).flatMap { if case .turn(let turn) = $0 { turn.id } else { nil } }
        let lines = ChatLines(
            openWork: [], foldSupervision: true, foldBackground: false, main: true,
            active: true, activePending: BackgroundFoldPending(interactionIDs: ["ix-live"]),
            timelinePolicy: policy, timelineEntries: [patrolMeta, lockedMeta, unknownMeta]
        ).build(blocks, live: liveID)

        // Only the completed, certified movable patrol round (seq 1..2) is folded.
        let groups = lines.compactMap { line -> BackgroundFoldSummary? in
            if case .backgroundGroup(_, _, _, let summary) = line.content { return summary }
            return nil
        }
        #expect(groups.count == 1)
        #expect(groups.first?.total == 1)
        #expect(groups.first?.parts.first?.category == .patrol)

        // Relay (outside), failed patrol, pending ask_user, locked unconfirmed, unknown class, live running tail,
        // and uncertified round without metadata all remain independently visible outside any background group.
        #expect(lines.contains { $0.holds("s3#0") })
        #expect(lines.contains { $0.holds("err#0") })
        #expect(lines.contains { $0.holds("s7#0") })
        #expect(lines.contains { $0.holds("s11#0") })
        #expect(lines.contains { $0.holds("s13#0") })
        #expect(lines.contains { $0.holds("s15#0") })
        #expect(lines.contains { $0.holds("s17#0") })

        // Same-class grouping compares actual TimelineEntryClass, not collapsed BackgroundFoldCategory (.notice).
        let briefingRound = [scheduled(21), narration(22)]
        let modeRound = [scheduled(23), narration(24)]
        let briefingMeta = TimelineEntryMeta(
            id: TimelineEntryID("tx:21"), classId: .todayBriefing, eligibility: .movable,
            anchor: TimelineAnchor(sourceKind: .transcript, seq: 21, throughSeq: 22)
        )
        let modeMeta = TimelineEntryMeta(
            id: TimelineEntryID("tx:23"), classId: .modeChange, eligibility: .movable,
            anchor: TimelineAnchor(sourceKind: .transcript, seq: 23, throughSeq: 24)
        )
        let noticeBlocks = ChatStore.rebuild(briefingRound + modeRound, settled: nil).blocks
        let noticeLines = ChatLines(
            openWork: [], foldSupervision: true, foldBackground: false, main: true,
            active: false, timelinePolicy: policy, timelineEntries: [briefingMeta, modeMeta]
        ).build(noticeBlocks, live: nil)
        let noticeGroups = noticeLines.compactMap { line -> BackgroundFoldSummary? in
            if case .backgroundGroup(_, _, _, let summary) = line.content { return summary }
            return nil
        }
        #expect(noticeGroups.count == 2)

        // Feed receipts fold only when feed timeline_entries certify them as movable; fallback/locked or uncertified stay outside.
        let movableFeed = try JSON.decoder.decode(FeedItem.self, from: Data(#"""
        {"id":"feed-ok","conversation":"main","kind":"routed","text":"Inbox auto-forward (ok)","at":"2026-12-26T00:00:01Z","body":{"from":"assistant","todo_forward_status":"forwarded"}}
        """#.utf8))
        let lockedFeed = try JSON.decoder.decode(FeedItem.self, from: Data(#"""
        {"id":"feed-fallback","conversation":"main","kind":"routed","text":"Inbox auto-forward (fallback)","at":"2026-12-26T00:00:02Z","body":{"from":"assistant","todo_forward_status":"fallback"}}
        """#.utf8))
        let missingMetaFeed = try JSON.decoder.decode(FeedItem.self, from: Data(#"""
        {"id":"feed-uncertified","conversation":"main","kind":"routed","text":"Inbox auto-forward (no meta)","at":"2026-12-26T00:00:03Z","body":{"from":"assistant","todo_forward_status":"forwarded"}}
        """#.utf8))
        let feedEntries = [
            TimelineEntryMeta(id: TimelineEntryID("fd:1"), classId: .inboxAutoForward, eligibility: .movable,
                              anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("feed-ok"))),
            TimelineEntryMeta(id: TimelineEntryID("fd:2"), classId: .inboxAutoForward, eligibility: .lockedOutside,
                              lockReason: .unconfirmed,
                              anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("feed-fallback"))),
        ]
        let movableFeed2 = try JSON.decoder.decode(FeedItem.self, from: Data(#"""
        {"id":"feed-ok-2","conversation":"main","kind":"routed","text":"Inbox auto-forward (ok 2)","at":"2026-12-26T00:00:01.5Z","body":{"from":"assistant","todo_forward_status":"forwarded"}}
        """#.utf8))
        let feedEntriesAll = feedEntries + [
            TimelineEntryMeta(id: TimelineEntryID("fd:3"), classId: .inboxAutoForward, eligibility: .movable,
                              anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("feed-ok-2"))),
        ]
        let groupedFeed = ChatLines.groupBackgroundActivity(
            [.feed(movableFeed), .feed(movableFeed2), .feed(lockedFeed), .feed(missingMetaFeed)],
            enabled: true, timelinePolicy: policy, timelineEntries: feedEntriesAll
        )
        #expect(groupedFeed.count == 3) // [group(feed-ok, feed-ok-2), feed(locked), feed(uncertified)]
        if case .backgroundGroup(_, let members, _, _) = groupedFeed[0].content {
            #expect(members.count == 2)
        } else { Issue.record("expected movable certified feed receipts to group") }
        if case .feed(let second) = groupedFeed[1].content {
            #expect(second.id == "feed-fallback")
        } else { Issue.record("expected locked feed receipt to remain outside") }
        if case .feed(let third) = groupedFeed[2].content {
            #expect(third.id == "feed-uncertified")
        } else { Issue.record("expected uncertified feed receipt to remain outside") }
    }

    @Test func replySpeechBehaviorRemainsUnchangedRegardlessOfTimelineAdoption() async throws {
        let store = ChatStore(key: SessionKey(machineID: "test", sessionID: UUID().uuidString))
        let user = Item(id: "u1#0", seq: 1, role: "user", kind: .text, text: "Status?")
        let answer = Item(id: "a2#0", seq: 2, role: "assistant", kind: .text, text: "All green.")
        _ = store.apply([user, answer], span: ItemSpan(history: "h1", from: 1, to: 2), backlog: true, hasMore: false)
        let session = try JSON.decoder.decode(Session.self, from: Data(#"""
        {"machine_id":"box","session_id":"main","title":"Main","cwd":"/a","status":"idle","state":"idle","assistant":true,"launcher":"claude","last_text":"All green."}
        """#.utf8))
        let turns = ReplySpeechTurns(key: key, last: user, session: nil)
        turns.received([answer], backlog: false)
        turns.sessionChanged(session)
        // The store builds its rows a moment after `apply`.
        let deadline = ContinuousClock.now + .seconds(4)
        while store.isRebuilding || !store.backlogBuilt, ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(5)) }
        let spoken = turns.take(from: store, foldBackground: true, foldRelay: false, needsAttention: false)
        #expect(spoken?.id == answer.id)
    }

    @Test func cachedSnapshotStaysVisibleOfflineAndReplacesWholePageWhenFoldModeChanges() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "timeline-offline-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let oldFold = backgroundFold(10, through: 13, rounds: 1, categories: [FoldCategoryCount(kind: "patrol", count: 1)])
        let ownerPrompt = item(14, role: "user", text: "Owner prompt")
        let ownerReply = item(15, text: "Owner reply")
        ChatCache.save(key, items: [oldFold, ownerPrompt, ownerReply], hasMore: true, history: "h1", covered: 15, in: folder)

        let hub = FakeHub()
        hub.on("GET", path) { _ in throw URLError(.notConnectedToInternet) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client

        // Cold start restores the cached snapshot immediately and keeps it visible when offline.
        let store = model.chat(key)
        await store.waitForCachedHistoryLoad()
        #expect(store.items.map(\.id) == [oldFold.id, ownerPrompt.id, ownerReply.id])
        await model.loadInitial(key)
        #expect(store.items.map(\.id) == [oldFold.id, ownerPrompt.id, ownerReply.id])

        // When the first network page arrives with a new fold grouping, reload replaces the page wholesale without
        // mixing the old background fold placeholder and the new grouping.
        let newGroupingPage = """
        {"items":[
          {"id":"s10#0","seq":10,"role":"user","kind":"text","text":"Patrol prompt"},
          {"id":"s11#0","seq":11,"role":"assistant","kind":"text","text":"Patrol reply"},
          {"id":"s14#0","seq":14,"role":"user","kind":"text","text":"Owner prompt"},
          {"id":"s15#0","seq":15,"role":"assistant","kind":"text","text":"Owner reply"}
        ],"has_more":true,"history":"h1","to_seq":15,
         "timeline_entries":[
           {"id":"tx:10","class_id":"patrol_followup","eligibility":"movable","anchor":{"source_kind":"transcript","seq":10,"through_seq":11}}
         ]}
        """
        hub.on("GET", path, json: newGroupingPage)
        await model.reload(key)
        #expect(store.items.map(\.id) == ["s10#0", "s11#0", "s14#0", "s15#0"])
        #expect(!store.items.contains { $0.id == oldFold.id })
        #expect(store.timelineEntries.map(\.id) == [TimelineEntryID("tx:10")])

        // Going offline again during a later fold reload still preserves the existing snapshot instead of blanking out.
        hub.on("GET", path) { _ in throw URLError(.notConnectedToInternet) }
        await model.reload(key)
        #expect(store.items.map(\.id) == ["s10#0", "s11#0", "s14#0", "s15#0"])
        #expect(store.timelineEntries.map(\.id) == [TimelineEntryID("tx:10")])
    }

    @Test func viewingBranchHistoryDoesNotReloadOrDropOlderPagesWhileRealPolicyChangeReloads() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "timeline-branch-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let policyA = try #require(UIPlacementTimelinePolicy.resolve(bucket: UIPlacementTimelineBucket(
            scope: UIPlacementScope("ios:compact"),
            entries: [UIPlacementTimelineEntry(classId: .patrolFollowup, position: .inside)],
            initialDisclosure: .collapsed, grouping: .sameClass
        )))
        let policyB = try #require(UIPlacementTimelinePolicy.resolve(bucket: UIPlacementTimelineBucket(
            scope: UIPlacementScope("ios:compact"),
            entries: [UIPlacementTimelineEntry(classId: .patrolFollowup, position: .outside)],
            initialDisclosure: .collapsed, grouping: .sameClass
        )))

        let hub = FakeHub()
        hub.on("GET", path, json: #"{"items":[{"id":"s14#0","seq":14,"role":"user","kind":"text","text":"Latest"},{"id":"s15#0","seq":15,"role":"assistant","kind":"text","text":"Reply"}],"has_more":true,"history":"h1","to_seq":15}"#)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        let store = model.chat(key)
        await model.loadInitial(key)
        // Load an older page so we can verify opening/closing branch history does not drop it.
        store.prepend([item(1, role: "user", text: "Older question"), item(2, text: "Older answer")], hasMore: false)
        #expect(store.items.map(\.id) == ["s1#0", "s2#0", "s14#0", "s15#0"])
        let requestsAfterLoad = hub.sent("GET", path).count

        // Opening and closing branch history suppresses folding at render time only without changing the reload fingerprint.
        var lastFingerprint = ChatView.timelineReloadFingerprint(assistant: true, backgroundActivity: false,
                                                                 viewingBranchHistory: false, policy: policyA)
        func step(viewingBranchHistory: Bool, policy: UIPlacementTimelinePolicy?) async -> UIPlacementTimelinePolicy? {
            let nextFingerprint = ChatView.timelineReloadFingerprint(assistant: true, backgroundActivity: false,
                                                                     viewingBranchHistory: viewingBranchHistory,
                                                                     policy: policy)
            if nextFingerprint != lastFingerprint {
                lastFingerprint = nextFingerprint
                await model.reload(key)
            }
            return ChatView.timelineRenderedPolicy(assistant: true, backgroundActivity: false,
                                                   viewingBranchHistory: viewingBranchHistory, policy: policy)
        }

        let whileViewingBranch = await step(viewingBranchHistory: true, policy: policyA)
        #expect(whileViewingBranch == nil)
        #expect(hub.sent("GET", path).count == requestsAfterLoad)
        #expect(store.items.map(\.id) == ["s1#0", "s2#0", "s14#0", "s15#0"])

        let afterClosingBranch = await step(viewingBranchHistory: false, policy: policyA)
        #expect(afterClosingBranch == policyA)
        #expect(hub.sent("GET", path).count == requestsAfterLoad)
        #expect(store.items.map(\.id) == ["s1#0", "s2#0", "s14#0", "s15#0"])

        // When the server timeline policy genuinely changes, reload DOES fire.
        let afterPolicyChange = await step(viewingBranchHistory: false, policy: policyB)
        #expect(afterPolicyChange == policyB)
        #expect(hub.sent("GET", path).count == requestsAfterLoad + 1)
    }

}
