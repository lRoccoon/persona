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

        rt.set("draft", .string("first"))
        XCTAssertTrue(rt.handle("send"))
        spin { posts.count == 1 }
        spin { rt.value(of: "sending") == .bool(false) }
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
}
