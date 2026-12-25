import Foundation
import LoomCore
import LoomCompiler
import XCTest
@testable import PersonaMacKit
@testable import PersonaMacLoom

/// Each send of a screen carries its own `client_msg_id`: the hub and the node take a repeated id as a retry of the
/// same send and deliver it once, so a screen that reused one would silently drop every later message. This runs a
/// screen in the Loom runtime with the host's `hub.clientID` (`HubClient.newClientID`), not a mock.
final class SendIDTests: XCTestCase {
    @MainActor
    private func spin(until condition: () -> Bool) {
        let deadline = Date().addingTimeInterval(2)
        while !condition() && Date() < deadline {
            RunLoop.main.run(until: Date().addingTimeInterval(0.005))
        }
    }

    @MainActor
    func testTwoSendsFromOneScreenCarryDifferentClientMessageIDs() throws {
        let profile = try loadBundledProfile()
        let libs = profile.libraries()
        var posts: [(String, [String: Value])] = []
        libs.implement("hub.clientID") { _ in .string(HubClient.newClientID()) }
        libs.implement("hub.followUpSteer") { _ in .null }
        libs.implementAsync("hub.post") { args, call in
            if case let .string(path) = args.first ?? .null, case let .record(body) = args.count > 1 ? args[1] : .null {
                var fields: [String: Value] = [:]
                for key in ["text", "client_msg_id"] { fields[key] = body[key] }
                posts.append((path, fields))
            }
            DispatchQueue.main.async { call.reply(.record(["ok": .bool(true)])) }
        }
        libs.implementAsync("hub.get") { _, call in
            DispatchQueue.main.async { call.reply(.record([:])) }
        }
        let doc = try Document(data: profile.compile("session", libraries: libs).encoded())
        let rt = LoomRuntime(document: doc, libraries: libs, trust: .app)
        rt.set("params", .record(["mid": .string("laptop"), "sid": .string("s-1")]))

        rt.set("listed", .bool(true))
        rt.set("draft", .string("first"))
        XCTAssertTrue(rt.handle("send"))
        spin { posts.count == 1 }
        spin { rt.value(of: "sending") == .bool(false) }
        rt.set("listed", .bool(true))
        rt.set("draft", .string("second"))
        XCTAssertTrue(rt.handle("send"))
        spin { posts.count == 2 }

        XCTAssertEqual(posts.map(\.0), ["/api/v1/sessions/laptop/s-1/messages", "/api/v1/sessions/laptop/s-1/messages"])
        XCTAssertEqual(posts.map { $0.1["text"] }, [.string("first"), .string("second")])
        let ids = posts.compactMap { post -> String? in
            if case let .string(id) = post.1["client_msg_id"] ?? .null { return id }
            return nil
        }
        XCTAssertEqual(ids.count, 2)
        XCTAssertFalse(ids.contains(""))
        XCTAssertEqual(Set(ids).count, ids.count, "Each send needs a distinct client message ID")
    }

    @MainActor
    func testBothChatsSendOneExplicitBooleanOrOmitTheKey() throws {
        let profile = try loadBundledProfile()
        let cases: [(text: String, preference: Value, expected: Value)] = [
            ("follow up", .bool(false), .bool(false)), ("follow up", .bool(true), .bool(true)),
            ("follow up", .null, .null), ("/clear", .bool(true), .null), ("/compact", .bool(true), .null),
            ("/clearer", .bool(true), .bool(true))
        ]
        for screen in ["persona", "session"] {
            for (text, preference, choice) in cases {
                let libs = profile.libraries()
                var posts: [Value] = []
                libs.implement("hub.clientID") { _ in .string("one") }
                let hasQuestion = screen == "session" && choice == .bool(false)
                let roster = ConversationSidebar.AssistantRoster(.record(["interject_background": preference]))
                let row: Value = .record(["machine_id": .string("m"), "session_id": .string("s"), "state": .string("working"),
                                          "assistant": .bool(screen == "persona")])
                libs.implement("hub.followUpSteer") { args in
                    XCTAssertEqual(args, [.string("m"), .string("s"), .string(text), .bool(hasQuestion)])
                    return roster.followUpSteer(machine: "m", session: "s", text: args[2].asString ?? "",
                                                sessions: [row], cardWaits: args[3] == .bool(true))
                }
                libs.implementAsync("hub.post") { args, call in
                    XCTAssertEqual(args.first, .string("/api/v1/sessions/m/s/messages"))
                    posts.append(args[1])
                    DispatchQueue.main.async { call.reply(.record([:])) }
                }
                libs.implementAsync("hub.get") { _, call in
                    DispatchQueue.main.async { call.reply(.record([:])) }
                }
                let doc = try Document(data: profile.compile(screen, libraries: libs).encoded())
                let rt = LoomRuntime(document: doc, libraries: libs, trust: .app)
                if screen == "persona" {
                    rt.set("selected", .record(["machine_id": .string("m"), "session_id": .string("s")]))
                } else {
                    rt.set("listed", .bool(true))
                    rt.set("params", .record(["mid": .string("m"), "sid": .string("s")]))
                }
                if hasQuestion { rt.set("cards", .list([.record(["kind": .string("question")])])) }
                rt.set("draft", .string("  \(text) \n"))
                XCTAssertTrue(rt.handle("send"))
                spin { !posts.isEmpty && rt.value(of: "sending") == .bool(false) }
                var body: LoomRecord = ["text": .string(text), "client_msg_id": .string("one")]
                if !choice.isNull { body["steer"] = choice }
                XCTAssertEqual(posts, [.record(body)], screen)
            }
        }
    }

    func testFollowUpUsesTheCurrentSessionAndProtectsPendingDecisions() throws {
        let working: LoomRecord = ["machine_id": .string("m"), "session_id": .string("s"), "state": .string("working")]
        func steer(_ extra: LoomRecord, preference: Value = .bool(true), card: Bool = false) -> Value {
            var row = working
            for (key, field) in extra { row[key] = field }
            let settings = ConversationSidebar.AssistantRoster(.record(["interject_background": preference]))
            return settings.followUpSteer(machine: "m", session: "s", text: "Update", sessions: [.record(row)], cardWaits: card)
        }
        XCTAssertEqual(steer([:]), .bool(true))
        XCTAssertEqual(steer(["assistant": .bool(true)], preference: .bool(false)), .bool(false))
        XCTAssertEqual(steer([:], preference: .null, card: true), .null)
        XCTAssertEqual(steer(["state": .string("idle")]), .null)
        XCTAssertEqual(steer(["machine_id": .string("another")]), .null)
        XCTAssertEqual(steer([:], card: true), .bool(false))
        XCTAssertEqual(steer(["state": .string("needs_you")]), .bool(false))
        XCTAssertEqual(steer(["pending_interactions": .int(1)]), .bool(false))
        XCTAssertEqual(steer(["compaction": .record(["state": .string("running")])]), .bool(false))
        XCTAssertEqual(steer(["pending_switch": .record([:])]), .bool(false))
    }
}
