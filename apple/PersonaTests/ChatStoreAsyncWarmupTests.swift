import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Targeted unit tests for `ChatStore` modular split and non-blocking asynchronous disk tail warm-up (P1 / P10).
@MainActor
struct ChatStoreAsyncWarmupTests {
    private static let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()

    private func makeItem(_ seq: Int, role: String = "assistant", text: String) -> Item {
        Item(
            id: "\(seq)#0",
            seq: seq,
            ts: Date(timeIntervalSince1970: Double(1_700_000_000 + seq)),
            role: role,
            kind: .text,
            text: text,
            toolUseID: nil,
            toolName: nil,
            toolInput: nil,
            isError: nil,
            image: nil
        )
    }

    @Test func coldInitDoesNotBlockSynchronouslyAndWarmsLargeChatTailThenFullHistory() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-async-tail-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "large-chat")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "payload-bytes-", count: 320)
        let items = (1...80).map { makeItem($0, text: "msg-\($0) \(body)") }
        ChatCache.save(key, items: items, hasMore: false, history: "h1", covered: 80, in: dir)

        let store = ChatStore(key: key, cacheFolder: dir)
        // Cold disk init returns immediately without reading `.tail.json` or `.json` synchronously on `@MainActor`.
        #expect(store.items.isEmpty)
        #expect(store.loadingCachedHistory)
        #expect(store.warmingCachedTail)

        // Stage 1 publishes the tail slice off `@MainActor`.
        await store.waitForTailWarmup()
        #expect(!store.warmingCachedTail)
        #expect(store.items.count >= ChatCache.tailItemLimit)
        #expect(store.items.last?.seq == 80)

        // Stage 2 finishes full history hydration seamlessly.
        await store.waitForCachedHistoryLoad()
        #expect(!store.loadingCachedHistory)
        #expect(store.items.count == 80)
        #expect(store.items.first?.seq == 1)
        #expect(store.items.last?.seq == 80)
        #expect(!store.hasMore)
        #expect(!store.rows.isEmpty)
        #expect(!store.blocks.isEmpty)
    }

    @Test func coldInitWarmsSmallChatAsynchronouslyAndBuildsDerivedState() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-async-small-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "small-chat")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let items = [
            makeItem(1, role: "user", text: "Hello"),
            makeItem(2, role: "assistant", text: "Hi there!"),
        ]
        ChatCache.save(key, items: items, hasMore: false, history: "h-small", covered: 2, in: dir)

        let store = ChatStore(key: key, cacheFolder: dir)
        #expect(store.items.isEmpty)
        #expect(store.loadingCachedHistory)

        await store.waitForCachedHistoryLoad()
        #expect(!store.loadingCachedHistory)
        #expect(!store.warmingCachedTail)
        #expect(store.items == items)
        #expect(store.history == "h-small")
        #expect(store.covered == 2)
        #expect(store.rows.count == 2)
    }

    @Test func liveReplaceCancelsInFlightAsyncDiskWarmupWithoutStitchingStaleItems() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-async-cancel-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "cancel-chat")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let oldItems = (1...10).map { makeItem($0, text: "old-\($0)") }
        ChatCache.save(key, items: oldItems, hasMore: false, history: "h1", covered: 10, in: dir)

        let store = ChatStore(key: key, cacheFolder: dir)
        #expect(store.loadingCachedHistory)

        let fresh = [makeItem(50, text: "live-50"), makeItem(51, text: "live-51")]
        store.replaceNative(with: fresh, hasMore: true, span: ItemSpan(history: "h1", from: 50, to: 51))
        #expect(!store.loadingCachedHistory)
        #expect(!store.warmingCachedTail)

        await store.waitForCachedHistoryLoad()
        try await Task.sleep(for: .milliseconds(60))
        #expect(store.items.map(\.seq) == [50, 51])
        #expect(store.hasMore)
    }

    @Test func queuedMemorySnapshotRestoresSynchronouslyWithoutDiskIO() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-queued-ram-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "ram-hit")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 5) }
        defer { gate.signal() }

        let items = [makeItem(1, role: "user", text: "queued")]
        ChatCache.queueSave(key, items: items, hasMore: false, history: "h-ram", covered: 1, in: dir)

        // Pending write queue is an O(1) RAM lookup — hydrates immediately without disk I/O.
        let store = ChatStore(key: key, cacheFolder: dir)
        #expect(store.items == items)
        #expect(store.history == "h-ram")
        #expect(!store.loadingCachedHistory)
        #expect(!store.warmingCachedTail)

        gate.signal()
        await CacheWrites.drain()
    }

    @Test func chatStoreInitHasNoSynchronousDiskReadsAndSplitFilesExist() throws {
        let coreSource = try String(contentsOf: Self.apple.appending(path: "Shared/ChatStore.swift"), encoding: .utf8)
        let initStart = try #require(coreSource.range(of: "init(key: SessionKey, cacheFolder: URL? = nil)"))
        let initEnd = try #require(coreSource.range(of: "var lastSeq: Int", range: initStart.upperBound..<coreSource.endIndex))
        let initBody = String(coreSource[initStart.lowerBound..<initEnd.lowerBound])
        #expect(!initBody.contains("ChatCache.loadTail("), "ChatStore.init must not call ChatCache.loadTail synchronously")
        #expect(!initBody.contains("ChatCache.load("), "ChatStore.init must not call ChatCache.load synchronously")
        #expect(initBody.contains("startAsyncDiskWarmup()"))

        let expectedFiles = [
            ("Shared/ChatTranscriptTypes.swift", "enum ChatBlock:"),
            ("Shared/ChatScreenParser.swift", "enum ScreenParser"),
            ("Shared/ChatCache.swift", "enum ChatCache"),
            ("Shared/ChatPendingMessages.swift", "struct PendingMessage:"),
            ("Shared/ChatStore+CacheWarmup.swift", "func startAsyncDiskWarmup()"),
            ("Shared/ChatStore+LiveAndFolds.swift", "func streamed("),
        ]
        for (rel, anchor) in expectedFiles {
            let text = try String(contentsOf: Self.apple.appending(path: rel), encoding: .utf8)
            #expect(text.contains(anchor), "\(rel) should contain \(anchor)")
        }
    }
}
