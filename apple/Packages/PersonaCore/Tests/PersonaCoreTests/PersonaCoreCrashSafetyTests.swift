import Foundation
import Synchronization
import XCTest
@testable import PersonaCore

/// End-to-end lifecycle and crash-safety tests across the Swift-to-Rust C FFI boundary.
/// Runs on both Linux and macOS to catch native aborts, panics, use-after-free, double-free,
/// and malformed-payload crashes without requiring an iOS simulator.
final class PersonaCoreCrashSafetyTests: XCTestCase {
    func testRepeatedCloseAndPostCloseOperationsFailCleanly() throws {
        let client = try PersonaCoreClient(config: Config(), callbacks: PersonaCoreCallbacks(run: { _ in }))
        try client.dispatch(.openChat(chat: "close-check", snapshot: ChatSnapshot(
            itemsJson: #"[{"id":"1#0","seq":1,"role":"user","kind":"text","text":"hello"}]"#,
            history: "h1", covered: 1, hasMore: false, loadedOnce: true
        )))
        try client.flush()
        let initial = try client.drain(chat: "close-check")
        XCTAssertEqual(initial.ops.count, 1)

        // Repeated closes must be idempotent and never double-free the native handle.
        client.close()
        client.close()
        client.close()

        XCTAssertThrowsError(try client.dispatch(.continueFill(chat: "close-check"))) { error in
            XCTAssertEqual(error as? PersonaCoreError, .closed)
        }
        XCTAssertThrowsError(try client.drain(chat: "close-check")) { error in
            XCTAssertEqual(error as? PersonaCoreError, .closed)
        }
        XCTAssertThrowsError(try client.flush()) { error in
            XCTAssertEqual(error as? PersonaCoreError, .closed)
        }
    }

    func testConcurrentDispatchDrainAndCloseDoesNotCrashOrDeadlock() async throws {
        // Race concurrent writers, drainers, and mid-flight close across multiple fresh cores.
        for round in 0..<8 {
            let client = try PersonaCoreClient(config: Config(), callbacks: PersonaCoreCallbacks(run: { _ in }))
            let chat = "race-\(round)"
            try client.dispatch(.openChat(chat: chat, snapshot: ChatSnapshot(
                itemsJson: "[]", history: "h\(round)", covered: 0, hasMore: false, loadedOnce: true
            )))

            await withTaskGroup(of: Void.self) { group in
                for worker in 0..<4 {
                    group.addTask {
                        for seq in 1...15 {
                            let batch = WireBatch(
                                itemsJson: #"[{"id":"\#(worker)-\#(seq)#0","seq":\#(seq),"role":"assistant","kind":"text","text":"msg \#(seq)"}]"#,
                                history: "h\(round)", fromSeq: Int64(seq - 1), toSeq: Int64(seq),
                                committedToSeq: nil, backlog: false, hasMore: nil, moreAfter: false
                            )
                            do {
                                try client.dispatch(.chat(chat: chat, event: .pushed(batch: batch)))
                            } catch PersonaCoreError.closed, PersonaCoreError.dispatchFailed {
                                return
                            } catch {
                                XCTFail("unexpected dispatch error: \(error)")
                                return
                            }
                            if seq.isMultiple(of: 3) {
                                _ = try? client.drain(chat: chat)
                            }
                        }
                    }
                }
                group.addTask {
                    await Task.yield()
                    client.close()
                }
            }
            client.close()
        }
    }

    func testAdversarialAndMalformedInputsAcrossClientAndProjectionsDoNotCrash() throws {
        let deepNest = String(repeating: "[", count: 256) + String(repeating: "]", count: 256)
        let hugeString = "\"" + String(repeating: "x", count: 65_536) + "\""
        let adversarialInputs: [String] = [
            "",
            "{",
            "[null, true, false, 1e9999]",
            #"{"items":"not-an-array"}"#,
            deepNest,
            hugeString,
            #"[{"id":null,"seq":-9223372036854775808}]"#,
            "\u{0000}\u{FFFF}\u{2028}\u{2029}",
        ]

        // Every pure C projection must handle malformed inputs without panicking or aborting.
        let projections: [(String, (String) throws -> String)] = [
            ("sort", PersonaCoreProjections.sort),
            ("answer", PersonaCoreProjections.answer),
            ("streamChunks", PersonaCoreProjections.streamChunks),
            ("turns", PersonaCoreProjections.turns),
            ("taskIndex", PersonaCoreProjections.taskIndex),
            ("viewedImages", PersonaCoreProjections.viewedImages),
        ]
        for (name, fn) in projections {
            for payload in adversarialInputs {
                do {
                    _ = try fn(payload)
                } catch is PersonaCoreProjectionError {
                    // Explicit error return is the expected safe path.
                } catch {
                    XCTFail("\(name) threw unexpected error type: \(error)")
                }
            }
        }
        for payload in ["", "{", "[1,2]", deepNest] {
            XCTAssertThrowsError(try PersonaCoreProjections.displayAnswer(optionLabelJSON: payload))
        }

        // Live client must survive malformed snapshots/batches and still process valid chats afterwards.
        let effects = Mutex<[Effect]>([])
        let client = try PersonaCoreClient(config: Config(), callbacks: PersonaCoreCallbacks(run: { effect in
            effects.withLock { $0.append(effect) }
        }))
        defer { client.close() }

        for (index, bad) in adversarialInputs.enumerated() {
            let chat = "bad-\(index)"
            try client.dispatch(.openChat(chat: chat, snapshot: ChatSnapshot(
                itemsJson: bad, history: "h", covered: 0, hasMore: false, loadedOnce: true
            )))
            try client.dispatch(.chat(chat: chat, event: .pushed(batch: WireBatch(
                itemsJson: bad, history: "h", fromSeq: 0, toSeq: 1,
                committedToSeq: nil, backlog: false, hasMore: nil, moreAfter: false
            ))))
        }
        try client.dispatch(.openChat(chat: "healthy", snapshot: ChatSnapshot(
            itemsJson: #"[{"id":"1#0","seq":1,"role":"user","kind":"text","text":"still alive"}]"#,
            history: "ok", covered: 1, hasMore: false, loadedOnce: true
        )))
        try client.flush()
        let patch = try client.drain(chat: "healthy")
        XCTAssertEqual(patch.ops.count, 1)
        XCTAssertEqual(patch.covered, 1)
    }

    func testEndToEndChatLifecyclePushUpdateGapFillAndMultiChatIsolation() throws {
        let recorded = Mutex<[Effect]>([])
        let wakes = Mutex<[String]>([])
        let client = try PersonaCoreClient(config: Config(), callbacks: PersonaCoreCallbacks(
            changedChat: { chat, _ in
                wakes.withLock { $0.append(chat) }
            },
            run: { effect in
                recorded.withLock { $0.append(effect) }
            }
        ))
        defer { client.close() }

        // 1. Open two isolated chats.
        try client.dispatch(.openChat(chat: "chat-a", snapshot: ChatSnapshot(
            itemsJson: #"[{"id":"1#0","seq":1,"role":"user","kind":"text","text":"hi"}]"#,
            history: "h-a", covered: 1, hasMore: false, loadedOnce: true
        )))
        try client.dispatch(.openChat(chat: "chat-b", snapshot: ChatSnapshot(
            itemsJson: #"[{"id":"1#0","seq":1,"role":"user","kind":"text","text":"separate"}]"#,
            history: "h-b", covered: 1, hasMore: false, loadedOnce: true
        )))
        try client.flush()
        XCTAssertEqual(try client.drain(chat: "chat-a").ops.count, 1)
        XCTAssertEqual(try client.drain(chat: "chat-b").ops.count, 1)

        // 2. Stream a live push with a sequence gap on chat-a -> triggers fetch effect while chat-b stays untouched.
        try client.dispatch(.chat(chat: "chat-a", event: .pushed(batch: WireBatch(
            itemsJson: #"[{"id":"4#0","seq":4,"role":"assistant","kind":"text","text":"after gap"}]"#,
            history: "h-a", fromSeq: 3, toSeq: 4, committedToSeq: nil, backlog: false, hasMore: nil, moreAfter: false
        ))))
        try client.flush()
        let hasFetch = recorded.withLock { list in
            list.contains {
                if case let .fetch(chat: c, request: _) = $0 { return c == "chat-a" }
                return false
            }
        }
        XCTAssertTrue(hasFetch, "sequence gap must emit a fetch effect for chat-a")

        // 3. Reconcile gap via .after batch and verify full ordered transcript.
        try client.dispatch(.chat(chat: "chat-a", event: .after(batch: WireBatch(
            itemsJson: #"[{"id":"2#0","seq":2,"role":"assistant","kind":"text","text":"mid-2"},{"id":"3#0","seq":3,"role":"assistant","kind":"text","text":"mid-3"}]"#,
            history: "h-a", fromSeq: 1, toSeq: 3, committedToSeq: 4, backlog: false, hasMore: false, moreAfter: false
        ))))
        try client.flush()
        let filled = try client.drain(chat: "chat-a")
        XCTAssertGreaterThanOrEqual(filled.covered, 3)
        XCTAssertTrue(try client.drain(chat: "chat-b").ops.isEmpty)

        // 4. Close chat-a cleanly while chat-b continues operating.
        try client.dispatch(.closeChat(chat: "chat-a"))
        try client.dispatch(.chat(chat: "chat-b", event: .pushed(batch: WireBatch(
            itemsJson: #"[{"id":"2#0","seq":2,"role":"assistant","kind":"text","text":"reply-b"}]"#,
            history: "h-b", fromSeq: 1, toSeq: 2, committedToSeq: 2, backlog: false, hasMore: false, moreAfter: false
        ))))
        try client.flush()
        let patchB = try client.drain(chat: "chat-b")
        XCTAssertEqual(patchB.ops.count, 1)
        XCTAssertEqual(patchB.covered, 2)
    }
}
