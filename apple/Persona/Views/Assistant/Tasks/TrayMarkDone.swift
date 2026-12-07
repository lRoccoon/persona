import SwiftUI

/// Mark Done in a Needs You row whose finished work waits for the owner's OK (`TaskDelivery.waitsForOwner`; #25010, the
/// web's `WaitingTaskRow` since #13541): nothing on the row approves the hold itself, so the owner closes the task here.
/// Two taps: the first arms it ("Confirm Mark Done?", or "Close Without Shipping?" while a pull request holds it), the
/// second closes the task and leaves Undo on the toast, which opens it again.
struct TrayMarkDone: View {
    let todo: TodoItem
    @State private var phase = Phase.idle

    enum Phase { case idle, armed, busy, done }

    var body: some View {
        Button(action: tap) {
            Text(label).buttonLabelLine()
                .opacity(phase == .busy ? 0 : 1).overlay { if phase == .busy { ProgressView().controlSize(.small) } }
        }
        .themedButton(prominent: phase == .armed)
        .disabled(phase == .busy || phase == .done)
        .accessibilityIdentifier(phase == .armed ? "action-tray.mark-done.confirm" : "action-tray.mark-done")
    }

    private var label: String {
        guard phase == .armed else { return String(localized: "Mark Done [To-dos Actions]") }
        return todo.delivery?.state == "pr" ? String(localized: "Close Without Shipping? [Action Tray]")
            : String(localized: "Confirm Mark Done? [Action Tray]")
    }

    private func tap() {
        guard phase == .armed else {
            Haptics.tap()
            phase = .armed
            return
        }
        phase = .busy
        let id = todo.id, title = todo.title
        Task {
            do {
                _ = try await TodoStore.shared.update(id: id, done: true)
                phase = .done
                Haptics.success()
                AppModel.shared.toast = Toast(String(localized: "Marked “\(title)” done [Action Tray]"), style: .success,
                                              action: .init(title: String(localized: "Undo"), run: { Task { await Self.reopen(id) } }))
            } catch {
                phase = .armed
                AppModel.shared.toast = Toast(String(localized: "Couldn't mark done: \(error.localizedDescription)"), style: .error)
            }
            TasksStore.shared.reloadTodos()
        }
    }

    private static func reopen(_ id: String) async {
        do {
            _ = try await TodoStore.shared.update(id: id, done: false)
            AppModel.shared.toast = Toast(String(localized: "Task reopened [Action Tray]"), style: .success)
        } catch {
            AppModel.shared.toast = Toast(String(localized: "Couldn't reopen: \(error.localizedDescription)"), style: .error)
        }
        TasksStore.shared.reloadTodos()
    }
}
