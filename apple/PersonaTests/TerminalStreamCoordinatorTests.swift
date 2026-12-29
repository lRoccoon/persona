import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct TerminalStreamCoordinatorTests {
    @Test func capabilityFlagsAndUsabilityRules() {
        let full: Set<String> = ["terminal_stream", "terminal_control", "terminal_scroll", "terminal_click"]
        #expect(TerminalStreamCoordinator.canStream(features: full))
        #expect(TerminalStreamCoordinator.canControl(features: full))
        #expect(TerminalStreamCoordinator.canScroll(features: full))
        #expect(TerminalStreamCoordinator.canClick(features: full))

        let empty: Set<String> = []
        #expect(!TerminalStreamCoordinator.canStream(features: empty))
        #expect(!TerminalStreamCoordinator.canControl(features: empty))
        #expect(!TerminalStreamCoordinator.canScroll(features: empty))
        #expect(!TerminalStreamCoordinator.canClick(features: empty))

        // Direct pane keys (pane:<id>) are usable even when no session row exists (#6327).
        let paneKey = SessionKey(group: "", machineID: "mac", sessionID: "pane:42")
        let normalKey = SessionKey(group: "", machineID: "mac", sessionID: "sess-1")
        #expect(TerminalStreamCoordinator.terminalUsable(nil, paneKey))
        #expect(!TerminalStreamCoordinator.terminalUsable(nil, normalKey))
        #expect(AppModel.terminalUsable(nil, paneKey))
        #expect(!AppModel.terminalUsable(nil, normalKey))
    }

    @Test func subscribeInputScrollClickUnsubscribeAndGroupReconnect() {
        let coordinator = TerminalStreamCoordinator()
        let keyA = SessionKey(group: "g1", machineID: "mac", sessionID: "pane:1")
        let keyB = SessionKey(group: "g2", machineID: "mac", sessionID: "pane:2")

        var sent: [[String: Any]] = []
        let send: ([String: Any]) -> Void = { sent.append($0) }

        // Refused when unusable or no socket sender.
        #expect(!coordinator.subscribe(keyA, epoch: nil, after: 0, canUse: false, send: send, handler: { _ in }))
        #expect(!coordinator.subscribe(keyA, epoch: nil, after: 0, canUse: true, send: nil, handler: { _ in }))
        #expect(coordinator.activeCount == 0)
        #expect(sent.isEmpty)

        // Subscribing sends expected payload and registers handler.
        var eventsA = 0
        var eventsB = 0
        let grid = TerminalGridSize(cols: 120, rows: 40)
        #expect(coordinator.subscribe(keyA, epoch: "ep-1", after: 17, grid: grid, takeover: true, canUse: true, send: send) { event in
            if case .reconnected = event { eventsA += 1 }
        })
        #expect(coordinator.subscribe(keyB, epoch: nil, after: 0, canUse: true, send: send) { event in
            if case .reconnected = event { eventsB += 1 }
        })
        #expect(coordinator.activeCount == 2)
        #expect(sent.count == 2)
        #expect(sent[0]["type"] as? String == "terminal_subscribe")
        #expect(sent[0]["epoch"] as? String == "ep-1")
        #expect(sent[0]["after_seq"] as? Int == 17)
        #expect(sent[0]["takeover"] as? Bool == true)
        let control = sent[0]["control"] as? [String: Int]
        #expect(control?["cols"] == 120 && control?["rows"] == 40)

        // Reconnect notification isolates by hub group.
        coordinator.notifyReconnected(group: "g1")
        #expect(eventsA == 1)
        #expect(eventsB == 0)

        // Input, scroll (skipping lines == 0), and click payloads.
        coordinator.sendInput(keyA, text: "ls\n", grid: grid, canUse: true, send: send)
        coordinator.sendScroll(keyA, lines: 0, at: (col: 1, row: 2), canUse: true, send: send)
        coordinator.sendScroll(keyA, lines: 5, at: (col: 3, row: 4), canUse: true, send: send)
        coordinator.sendClick(keyA, column: 7, row: 9, canUse: true, send: send)
        #expect(sent.count == 5)
        #expect(sent[2]["type"] as? String == "terminal_input")
        #expect(sent[2]["text"] as? String == "ls\n")
        #expect(sent[3]["scroll"] as? Int == 5)
        #expect(sent[3]["at"] as? [Int] == [3, 4])
        #expect(sent[4]["click"] as? [Int] == [7, 9])

        // Unsubscribe is idempotent and sends terminal_unsubscribe once.
        coordinator.unsubscribe(keyA, send: send)
        coordinator.unsubscribe(keyA, send: send)
        #expect(sent.count == 6)
        #expect(sent[5]["type"] as? String == "terminal_unsubscribe")
        #expect(!coordinator.hasHandler(for: keyA))
        #expect(coordinator.hasHandler(for: keyB))

        // Forgetting a group drops its remaining handlers.
        coordinator.forget(groups: ["g2"])
        #expect(coordinator.activeCount == 0)
    }

    @Test func appModelDispatchesTerminalEventsAndReconnectsThroughCoordinator() {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("terminal-coordinator-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        model.forgetRestoredForTests()
        let paneKey = SessionKey(group: "", machineID: "mac", sessionID: "pane:99")

        var reconnected = 0
        var dispatched = 0
        #expect(model.terminalStreams.subscribe(paneKey, epoch: nil, after: 0, canUse: true, send: { _ in }) { event in
            switch event {
            case .reconnected: reconnected += 1
            default: dispatched += 1
            }
        })

        // `.hello` for group "" notifies terminal coordinator handlers in that group only.
        model.handle(.hello(HubHello()), group: "")
        #expect(reconnected == 1)

        // `.terminal` event routes directly through `terminalStreams`.
        model.handle(.terminal(paneKey, .reconnected), group: "")
        #expect(reconnected == 2)
        #expect(dispatched == 0)

        model.terminalUnsubscribe(paneKey)
        #expect(!model.terminalStreams.hasHandler(for: paneKey))
    }
}
