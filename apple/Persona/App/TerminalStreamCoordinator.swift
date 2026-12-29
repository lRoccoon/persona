import Foundation
import PersonaWire

/// Terminal live-stream subscription, control input, and reconnect dispatch coordinator extracted from `AppModel`.
///
/// Owns active per-session terminal event handlers, capability checks, and WebSocket message payload formatting
/// (`terminal_subscribe`, `terminal_input`, `terminal_unsubscribe`) without storing observable state on `AppModel`.
final class TerminalStreamCoordinator {
    /// Active terminal views streaming each session (one at a time; a newer subscriber replaces the handler).
    private var handlers: [SessionKey: (TerminalEvent) -> Void] = [:]

    var activeCount: Int { handlers.count }
    func hasHandler(for key: SessionKey) -> Bool { handlers[key] != nil }

    // MARK: Capability checks

    static func canStream(features: Set<String>) -> Bool { features.contains("terminal_stream") }
    static func canControl(features: Set<String>) -> Bool { features.contains("terminal_control") }
    static func canScroll(features: Set<String>) -> Bool { features.contains("terminal_scroll") }
    static func canClick(features: Set<String>) -> Bool { features.contains("terminal_click") }

    /// A session's terminal can be streamed and driven when its row allows it, or when addressed directly as a pane
    /// (`pane:<id>`, a plain terminal with no session row, #6327).
    nonisolated static func terminalUsable(_ session: Session?, _ key: SessionKey) -> Bool {
        session.map(\.canTerminal) ?? key.isPane
    }

    // MARK: Wire message builders

    static func subscribeMessage(
        for key: SessionKey,
        epoch: String?,
        after: Int,
        grid: TerminalGridSize? = nil,
        takeover: Bool = false
    ) -> [String: Any] {
        var msg: [String: Any] = [
            "type": "terminal_subscribe",
            "machine_id": key.machineID,
            "session_id": key.sessionID
        ]
        if let epoch {
            msg["epoch"] = epoch
            msg["after_seq"] = after
        }
        if let grid {
            msg["control"] = ["cols": grid.cols, "rows": grid.rows]
        }
        if takeover {
            msg["takeover"] = true
        }
        return msg
    }

    static func inputMessage(for key: SessionKey, text: String, grid: TerminalGridSize? = nil) -> [String: Any] {
        var msg: [String: Any] = [
            "type": "terminal_input",
            "machine_id": key.machineID,
            "session_id": key.sessionID
        ]
        if !text.isEmpty { msg["text"] = text }
        if let grid { msg["control"] = ["cols": grid.cols, "rows": grid.rows] }
        return msg
    }

    static func scrollMessage(for key: SessionKey, lines: Int, at: (col: Int, row: Int)?) -> [String: Any] {
        var msg: [String: Any] = [
            "type": "terminal_input",
            "machine_id": key.machineID,
            "session_id": key.sessionID,
            "scroll": lines
        ]
        if let at { msg["at"] = [at.col, at.row] }
        return msg
    }

    static func clickMessage(for key: SessionKey, column: Int, row: Int) -> [String: Any] {
        [
            "type": "terminal_input",
            "machine_id": key.machineID,
            "session_id": key.sessionID,
            "click": [column, row]
        ]
    }

    static func unsubscribeMessage(for key: SessionKey) -> [String: Any] {
        [
            "type": "terminal_unsubscribe",
            "machine_id": key.machineID,
            "session_id": key.sessionID
        ]
    }

    // MARK: Stream lifecycle & dispatch

    @discardableResult
    func subscribe(
        _ key: SessionKey,
        epoch: String?,
        after: Int,
        grid: TerminalGridSize? = nil,
        takeover: Bool = false,
        canUse: Bool,
        send: (([String: Any]) -> Void)?,
        handler: @escaping (TerminalEvent) -> Void
    ) -> Bool {
        guard canUse, let send else { return false }
        handlers[key] = handler
        send(Self.subscribeMessage(for: key, epoch: epoch, after: after, grid: grid, takeover: takeover))
        return true
    }

    func sendInput(
        _ key: SessionKey,
        text: String,
        grid: TerminalGridSize? = nil,
        canUse: Bool,
        send: (([String: Any]) -> Void)?
    ) {
        guard canUse else { return }
        send?(Self.inputMessage(for: key, text: text, grid: grid))
    }

    func sendScroll(
        _ key: SessionKey,
        lines: Int,
        at: (col: Int, row: Int)?,
        canUse: Bool,
        send: (([String: Any]) -> Void)?
    ) {
        guard canUse, lines != 0 else { return }
        send?(Self.scrollMessage(for: key, lines: lines, at: at))
    }

    func sendClick(
        _ key: SessionKey,
        column: Int,
        row: Int,
        canUse: Bool,
        send: (([String: Any]) -> Void)?
    ) {
        guard canUse else { return }
        send?(Self.clickMessage(for: key, column: column, row: row))
    }

    func unsubscribe(_ key: SessionKey, send: (([String: Any]) -> Void)?) {
        guard handlers.removeValue(forKey: key) != nil else { return }
        send?(Self.unsubscribeMessage(for: key))
    }

    func dispatch(_ key: SessionKey, event: TerminalEvent) {
        handlers[key]?(event)
    }

    func notifyReconnected(group: String) {
        for (key, handler) in handlers where key.group == group {
            handler(.reconnected)
        }
    }

    func forget(groups gone: Set<String>) {
        handlers = handlers.filter { !gone.contains($0.key.group) }
    }

    func clearAll() {
        handlers.removeAll()
    }
}

// MARK: - AppModel Terminal Stream Forwarding

extension AppModel {
    func canStreamTerminal(_ group: String) -> Bool {
        TerminalStreamCoordinator.canStream(features: features(group))
    }

    /// The hub can let the phone drive a terminal at its own size (`terminal_control`).
    func canControlTerminal(_ group: String) -> Bool {
        TerminalStreamCoordinator.canControl(features: features(group))
    }

    /// The hub takes the wheel over a terminal the app drives (terminal_input scroll) to herdr.
    func canScrollTerminal(_ group: String) -> Bool {
        TerminalStreamCoordinator.canScroll(features: features(group))
    }

    /// The hub takes a tap on a terminal the app drives (terminal_input click) to herdr as a click.
    func canClickTerminal(_ group: String) -> Bool {
        TerminalStreamCoordinator.canClick(features: features(group))
    }

    /// The terminal of key can be streamed and typed into: what its session's row says (a read-only Agent's has none),
    /// or a pane addressed directly (`pane:<id>`, a plain terminal), which has no row (#6327).
    func canUseTerminal(_ key: SessionKey) -> Bool {
        Self.terminalUsable(session(key), key)
    }

    nonisolated static func terminalUsable(_ session: Session?, _ key: SessionKey) -> Bool {
        TerminalStreamCoordinator.terminalUsable(session, key)
    }

    /// Starts (or continues, with the last epoch and seq the view holds) a session's terminal stream.
    @discardableResult
    func terminalSubscribe(
        _ key: SessionKey,
        epoch: String?,
        after: Int,
        grid: TerminalGridSize? = nil,
        takeover: Bool = false,
        handler: @escaping (TerminalEvent) -> Void
    ) -> Bool {
        let send = socket(key.group).map { sock in { (msg: [String: Any]) in sock.send(msg) } }
        return terminalStreams.subscribe(
            key,
            epoch: epoch,
            after: after,
            grid: grid,
            takeover: takeover,
            canUse: canUseTerminal(key),
            send: send,
            handler: handler
        )
    }

    /// Typed into a terminal the phone drives: bytes go straight to it over the WebSocket.
    func terminalInput(_ key: SessionKey, _ text: String, grid: TerminalGridSize? = nil) {
        let send = socket(key.group).map { sock in { (msg: [String: Any]) in sock.send(msg) } }
        terminalStreams.sendInput(key, text: text, grid: grid, canUse: canUseTerminal(key), send: send)
    }

    /// The mouse wheel over a terminal the app drives, in lines (> 0 back in history), over a cell of its screen.
    func terminalScroll(_ key: SessionKey, lines: Int, at: (col: Int, row: Int)?) {
        let send = socket(key.group).map { sock in { (msg: [String: Any]) in sock.send(msg) } }
        terminalStreams.sendScroll(key, lines: lines, at: at, canUse: canUseTerminal(key), send: send)
    }

    /// A tap on a terminal the app drives: a left click at that cell of its screen (0-based).
    func terminalClick(_ key: SessionKey, column: Int, row: Int) {
        let send = socket(key.group).map { sock in { (msg: [String: Any]) in sock.send(msg) } }
        terminalStreams.sendClick(key, column: column, row: row, canUse: canUseTerminal(key), send: send)
    }

    func terminalUnsubscribe(_ key: SessionKey) {
        let send = socket(key.group).map { sock in { (msg: [String: Any]) in sock.send(msg) } }
        terminalStreams.unsubscribe(key, send: send)
    }
}
