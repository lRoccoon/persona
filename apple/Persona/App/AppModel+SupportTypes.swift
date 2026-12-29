import Foundation
import Observation
import PersonaWire
import SwiftUI
import UIKit

enum AppTab: String, Hashable {
    case assistant, chats, mail, settings
    /// First-class Messages surface; keeps persisted raw value `"feishu"` so existing devices restore seamlessly.
    case messages = "feishu"
    /// Backward-compatible alias for older callers and tests.
    static let feishu: AppTab = .messages
}

struct Toast: Identifiable, Equatable {
    /// `later`: it has not happened yet and will by itself.
    enum Style { case info, success, error, later }
    /// A button on the toast (Undo): it runs, and the toast goes.
    struct Action {
        let title: String
        let run: @MainActor () -> Void
    }
    let id = UUID()
    let message: String
    let style: Style
    let action: Action?
    /// A second button before `action` (Undo beside View).
    let secondary: Action?
    /// An explicit display window for flows whose Undo timing is shared across clients.
    let duration: Duration?
    /// Completes a deferred operation when this toast leaves. The Undo action runs before dismissal.
    let onDismiss: (@MainActor () -> Void)?

    init(_ message: String, style: Style = .info, action: Action? = nil, secondary: Action? = nil,
         duration: Duration? = nil, onDismiss: (@MainActor () -> Void)? = nil) {
        self.message = message
        self.style = style
        self.action = action
        self.secondary = secondary
        self.duration = duration
        self.onDismiss = onDismiss
    }

    static func == (a: Toast, b: Toast) -> Bool { a.id == b.id }

    /// A message only on this phone was deleted (#4626): Undo brings it back.
    static func messageDeleted(undo: @escaping @MainActor () -> Void) -> Toast {
        Toast(String(localized: "Message deleted"), style: .success, action: Action(title: String(localized: "Undo"), run: undo))
    }
}

#if os(visionOS)
/// No taptic engine on Apple Vision Pro: the system's own sounds and the hover effect are the feedback.
enum Haptics {
    static func tap() {}
    static func selection() {}
    static func success() {}
    static func error() {}
    static func attention() {}
}
#else
enum Haptics {
    static func tap() { UIImpactFeedbackGenerator(style: .light).impactOccurred() }
    /// A tick as something dragged reaches a new place (a to-do on the calendar at the next quarter hour or day).
    static func selection() { UISelectionFeedbackGenerator().selectionChanged() }
    static func success() { UINotificationFeedbackGenerator().notificationOccurred(.success) }
    static func error() { UINotificationFeedbackGenerator().notificationOccurred(.error) }
    static func attention() { UINotificationFeedbackGenerator().notificationOccurred(.warning) }
}
#endif

/// The hub's receipts for the sends this app waits on (`SendReceipts`; docs/protocol/protocol.md "Message feedback
/// (#5258)"). A sender expects its `client_msg_id` or op id before it sends and keeps the cell it is given, and forgets
/// it once the HTTP answer comes, not when it stops waiting for one: the hub's final state still says how the send
/// ended. A receipt the socket trusted (`LiveConnection.receiptTrust`) moves that cell alone, so other sends' receipts,
/// every session's included, draw nothing. The cell keeps the final state after the table lets the id go.
final class SendReceiptStore {
    private var table = SendReceipts()
    private var cells: [SendReceipt.Key: SendReceiptCell] = [:]

    /// The sends still waiting on a receipt.
    var waiting: Int { table.count }

    /// Before sending under `key` to `target`: the cell its receipts land in.
    @discardableResult
    func expect(_ key: SendReceipt.Key, target: SendReceipt.Target) -> SendReceiptCell {
        let cell = SendReceiptCell()
        if let gone = table.expect(key, target: target) { cells[gone] = nil }
        cells[key] = cell
        return cell
    }

    @discardableResult
    func received(_ receipt: SendReceipt) -> SendReceipt.State? {
        guard let state = table.apply(receipt), let cell = cells[receipt.key] else { return nil }
        cell.state = state
        if state.isFinal { cells[receipt.key] = nil }
        return state
    }

    /// The sender has its answer: later receipts for `key` are ignored.
    func forget(_ key: SendReceipt.Key) {
        table.forget(key)
        cells[key] = nil
    }
}

/// One send's receipt as `SendReceiptStore.expect` hands it out: nil while the hub has said nothing (Sending).
@Observable final class SendReceiptCell {
    fileprivate(set) var state: SendReceipt.State?
}

/// Questions and approvals waiting, as the tab bar counts them: the Persona tab's (its conversations') and the Agents
/// tab's (the agents', muted ones left out).
nonisolated struct TabBadges: Equatable, Sendable {
    var assistant: Int?
    var agents: Int?

    /// Whose the agent `key` is, for what counts it: one of Persona's own conversations, a quiet task's agent (#1731:
    /// the main conversation tells about it), a muted one (it or its space, `Pins.mutes`, the hub's rule), or one of
    /// the Agents tab's. The tab badges and Siri's intents (`IntentPicker.visible`) go by this one rule.
    nonisolated enum Place: Hashable, Sendable { case assistant, quiet, muted, agents }

    static func place(_ key: SessionKey, session s: Session?, quiet: Bool, mutes: Pins?) -> Place {
        if s?.assistant == true { return .assistant }
        if quiet { return .quiet }
        let space = s?.spaceName.map { "\(key.machineID)/\($0)" }
        return mutes?.mutes(session: AppModel.pinKey(session: key), space: space) == true ? .muted : .agents
    }
}

/// Who shows the app's tabs, told of each new one as it is set (`AppModel.tabRouter`): the iPhone's shell.
@MainActor protocol TabRouter: AnyObject {
    func route(_ tab: AppTab, in model: AppModel)
    func show(_ page: ShellPage)
    /// True while a surface outside `AppTab` (More or a pinned tab) is in front, so routing back to the already
    /// selected tab must still reach `route(_:in:)` (#39284).
    var isCoveringTab: Bool { get }
}

extension TabRouter {
    var isCoveringTab: Bool { false }
}
