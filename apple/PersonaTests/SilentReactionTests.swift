import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct SilentReactionTests {
    private func round(_ wrapper: String = "persona_call") -> [Item] {
        var input = Item(id: "one", seq: 1, role: "user", kind: .text, text: "Reaction")
        input.source = .object(["kind": .string("reaction"), "reaction_id": .string("relay-7")])
        let call = Item(id: "two", seq: 2, role: "assistant", kind: .toolUse, toolUseID: "call",
                        toolName: "mcp__persona__" + wrapper,
                        toolInput: .object(["name": .string("message_react"), "arguments": .object([:])]))
        let result = Item(id: "three", seq: 3, role: "user", kind: .toolResult,
                          text: #"{"disposition":"silent","reaction_id":"relay-7"}"#, toolUseID: "call")
        return [input, call, result, Item(id: "four", seq: 4, role: "assistant", kind: .text, text: "Received")]
    }

    private func project(_ items: [Item], live: Bool = false, pending: BackgroundFoldPending? = nil) -> ChatLines.Projection {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        return ChatLines(openWork: [], foldSupervision: true, main: true, active: live, activePending: pending)
            .projection(blocks, live: nil)
    }

    @Test func successfulPairMovesToActivityOnlyAfterCompletion() {
        for wrapper in ["persona_call", "persona_tool_call"] {
            let items = round(wrapper)
            #expect(project(items).timeline.isEmpty)
            #expect(!project(items).activity.isEmpty)
            #expect(!project(items, live: true).timeline.isEmpty)
            #expect(!project(items, pending: BackgroundFoldPending(toolUseIDs: ["call"])).timeline.isEmpty)
            #expect(!project(Array(items.dropFirst())).timeline.isEmpty)
            #expect(!project(items + [items[2]]).timeline.isEmpty)
        }
    }

    @Test func malformedReceiptsStayVisible() {
        let prefix = #"{"disposition":"silent","reaction_id":"relay-7","#
        for suffix in [#""noop":true}"#, #""downgraded":true}"#, #""reaction_id":"relay-7"}"#,
                       #""react\u0069on_id":"relay-7"}"#, #""x":{"a":1,"a":2}}"#, #""x":tru"#,
                       #""x":fals"#, #""x":nul"#, #""x":"\u+041"}"#, #""x":"\u\#u{FF10}041"}"#,
                       #""x":"\u111"}"#, #""x":"\u0 01"}"#] {
            var items = round()
            items[2].text = prefix + suffix
            #expect(!project(items).timeline.isEmpty)
        }
    }

    @Test func barriersAndPromotionsKeepTheReply() {
        let changes: [(inout [Item]) -> Void] = [
            { $0[0].queued = true },
            { $0[0].source = .object(["kind": .string("reaction"), "reaction_id": .string("relay-8")]) },
            { $0[0].source = .object(["kind": .string("reaction"), "reaction_id": .string("relay-7"), "owner_quoted": .bool(true)]) },
            { $0[1].fullSize = 100 },
            { $0[1].toolInput = .object(["name": .string("message_react"), "arguments": .object(["zz_persona_clipped": .bool(true)])]) },
            { $0[2].stored = .object(["complete": .bool(false)]) },
            { $0[2].isError = true },
            { $0[2].toolUseID = "other" },
            { $0.insert(Item(id: "partial", seq: 2, role: "assistant", kind: .fold), at: 1) },
        ]
        for change in changes {
            var items = round()
            change(&items)
            #expect(!project(items).timeline.isEmpty)
        }
        for name in ["approval", "ui_confirm", "ask_decision", "plan_start", "supervision_finish", "ask_user", "phone_notify"] {
            var items = round()
            let call = Item(id: "prior", seq: 1, role: "assistant", kind: .toolUse, toolUseID: "prior",
                            toolName: "persona_tool_call", toolInput: .object(["name": .string(name)]))
            let result = Item(id: "prior-result", seq: 1, role: "user", kind: .toolResult, text: "{}", toolUseID: "prior")
            items.insert(contentsOf: [call, result], at: 1)
            #expect(!project(items).timeline.isEmpty)
        }
    }

    @Test func absorbedWakeCannotTakeTheOwnersAnswer() {
        let owner = Item(id: "question", seq: 0, role: "user", kind: .text, text: "Question")
        let tool = Item(id: "work", seq: 0, role: "assistant", kind: .toolUse, toolUseID: "work", toolName: "Read")
        let projection = project([owner, tool] + round())
        #expect(projection.activity.isEmpty)
        #expect(!projection.timeline.isEmpty)
    }

    @Test func persistedDeliveryRequiresTheExactRelayPrefixAndID() {
        var opening = round()[0]
        opening.source = nil
        opening.text = #"<persona-context kind="message-source">{"kind":"reaction","reaction_id":"relay-7","relay_id":"relay-7"}</persona-context>"#
        opening.clientMsgID = "segment-once:relay-7"
        #expect(MessageSource.of(opening)?.reactionID == "relay-7")
        opening.clientMsgID = "segment-once:relay-8"
        #expect(MessageSource.of(opening) == nil)
        opening.clientMsgID = "segment-once:custom"
        opening.text = opening.text?.replacingOccurrences(of: "relay-7", with: "custom")
        #expect(MessageSource.of(opening) == nil)
    }

    @Test func silentCloseSplitsUnfinishedOwnerOnlyWithoutLaterAnswer() {
        let owner = Item(id: "question", seq: 0, role: "user", kind: .text, text: "Question")
        let tool = Item(id: "work", seq: 0, role: "assistant", kind: .toolUse, toolUseID: "work", toolName: "Read")
        for wrapper in ["persona_call", "persona_tool_call"] {
            let wake = Array(round(wrapper).dropLast())
            let items = [owner, tool] + wake
            #expect(Supervision.quietClose(wake, results: ["call": wake[2]])?.id == "two")
            #expect(ChatStore.rebuild(items, settled: nil).blocks.count == 2)
            #expect(!project(items).activity.isEmpty)
            #expect(!project(items).timeline.isEmpty)
            var invalid = items
            invalid[4].text = #"{"disposition":"silent","reaction_id":"other"}"#
            #expect(ChatStore.rebuild(invalid, settled: nil).blocks.count == 1)
            #expect(project(invalid).activity.isEmpty)
            let later = items + [round()[3]]
            #expect(ChatStore.rebuild(later, settled: nil).blocks.count == 1)
            #expect(project(later).activity.isEmpty)
        }
    }

    @Test func serverBackgroundBlockDoesNotInvalidatePreviousReaction() {
        var server = Item(id: "server", seq: 5, role: "assistant", kind: .fold)
        server.fold = Fold(items: 2, tools: 1, thoughts: 0, throughSeq: 6, throughID: "six", scope: "background", rounds: 1)
        let result = project(round() + [server])
        #expect(!result.activity.isEmpty)
        #expect(!result.timeline.isEmpty)
    }

    @Test func orphanReceiptsAndReviewEscalationsStayVisible() {
        for text in [#"{"owner_action":true,"background":true}"#, #"{"verdict":"needs_user","background":true}"#] {
            let reply = Item(id: "review-result", seq: 1, role: "user", kind: .toolResult, text: text, toolUseID: "review")
            for verdict in ["accepted", "parked", "rework", "other"] {
                let use = Item(id: "review", seq: 1, role: "assistant", kind: .toolUse, toolUseID: "review",
                               toolName: "task_review", toolInput: .object(["verdict": .string(verdict)]))
                var items = round()
                items.insert(contentsOf: [use, reply], at: 1)
                #expect(project(items).activity.isEmpty)
            }
            for error in [false, true] {
                var items = round()
                var orphan = reply
                orphan.isError = error
                if error { orphan.toolUseID = nil }
                items.insert(orphan, at: 1)
                #expect(project(items).activity.isEmpty)
                #expect(!project(items).timeline.isEmpty)
            }
        }
    }
}
