import SwiftUI

/// Localized copy for removing a paired computer (`machine_remove`, docs/protocol/protocol.md "Removing a computer").
nonisolated enum MachineRemovalText {
    static func displayName(for machine: Machine) -> String {
        let trimmed = machine.name.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? machine.id : trimmed
    }

    static var actionTitle: String { String(localized: "Remove Computer") }
    static var removingTitle: String { String(localized: "Removing…") }

    static func confirmTitle(name: String) -> String {
        String(localized: "Remove “\(name)”?")
    }

    static func confirmMessage(name: String) -> String {
        String(localized: "This removes \(name) from your computers and revokes its Persona Link pairing immediately. Running agents on the computer aren't stopped, and browser logins or app permissions on it aren't changed. To connect it again later, pair it as a new computer.")
    }

    static func removedNotice(name: String) -> String {
        String(localized: "Removed \(name)")
    }

    static func removedRestartNotice(name: String) -> String {
        String(localized: "Removed \(name). Restart the hub to finish removing it from the list.")
    }

    static func failureToast(_ reason: String) -> String {
        String(localized: "Couldn't remove computer: \(reason)")
    }
}

/// Presentation and confirmation state for removing a paired computer from its detail page.
/// Kept trivial on `init` so `@State` initialization stays cheap (docs/apple/performance.md, P3).
@Observable
final class MachineRemovalController {
    enum Outcome: Equatable {
        case removed(notice: String, restartRequired: Bool)
        case failed(message: String)
    }

    var confirming = false
    private(set) var busy = false
    private(set) var errorMessage: String?
    private(set) var restartRequiredNotice: String?

    init() {}

    func canShowSection(canRemove: Bool) -> Bool {
        canRemove || busy || errorMessage != nil || restartRequiredNotice != nil
    }

    func canShowButton(canRemove: Bool) -> Bool {
        (canRemove || busy) && restartRequiredNotice == nil
    }

    func canTapButton(canRemove: Bool) -> Bool {
        canRemove && !busy && restartRequiredNotice == nil
    }

    func requestConfirmation(canRemove: Bool) {
        guard canTapButton(canRemove: canRemove) else { return }
        errorMessage = nil
        confirming = true
    }

    func cancelConfirmation() {
        confirming = false
    }

    func clearError() {
        errorMessage = nil
    }

    func reset() {
        confirming = false
        busy = false
        errorMessage = nil
        restartRequiredNotice = nil
    }

    @discardableResult
    func confirmRemoval(
        name: String,
        canRemove: Bool,
        perform: () async throws -> MachineRemoveResult
    ) async -> Outcome? {
        confirming = false
        guard !busy else { return nil }
        guard canRemove else {
            let message = RemovalError.machineUnavailable.localizedDescription
            errorMessage = message
            return .failed(message: message)
        }
        busy = true
        errorMessage = nil
        defer { busy = false }
        do {
            let result = try await perform()
            if result.restartRequired {
                let notice = MachineRemovalText.removedRestartNotice(name: name)
                restartRequiredNotice = notice
                return .removed(notice: notice, restartRequired: true)
            }
            let notice = MachineRemovalText.removedNotice(name: name)
            return .removed(notice: notice, restartRequired: false)
        } catch {
            if error.isCancellation { return nil }
            let reason = error.shown ?? error.localizedDescription
            errorMessage = reason
            return .failed(message: reason)
        }
    }
}

/// Destructive "Remove Computer" section at the bottom of `MachineDetailView`.
/// Keeps `@Environment(\.dismiss)` scoped here rather than on the full detail page (P5).
struct MachineRemoveSection: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let ref: MachineRef
    let machine: Machine
    @State private var removal = MachineRemovalController()

    var body: some View {
        let canRemove = model.canRemoveMachine(ref)
        let name = MachineRemovalText.displayName(for: machine)
        if removal.canShowSection(canRemove: canRemove) {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                if let notice = removal.restartRequiredNotice {
                    NoticeBanner(text: notice, tone: .caution, symbol: Theme.Icon.info, lineLimit: nil)
                        .accessibilityIdentifier("machine.remove.restartNotice")
                }
                if let errorMessage = removal.errorMessage {
                    NoticeBanner(text: errorMessage, tone: .danger, lineLimit: nil, dismiss: { removal.clearError() })
                        .accessibilityIdentifier("machine.remove.error")
                }
                if removal.canShowButton(canRemove: canRemove) {
                    Button {
                        Haptics.tap()
                        removal.requestConfirmation(canRemove: canRemove)
                    } label: {
                        HStack(spacing: Theme.Space.s) {
                            ThemedIcon(Theme.Icon.delete)
                                .font(Theme.Font.body)
                                .foregroundStyle(Theme.danger)
                                .scaledFrame(width: Theme.Size.icon)
                            Text(removal.busy ? MachineRemovalText.removingTitle : MachineRemovalText.actionTitle)
                                .font(Theme.Font.body)
                                .foregroundStyle(Theme.danger)
                                .lineLimit(1)
                                .minimumScaleFactor(0.85)
                            Spacer(minLength: Theme.Space.s)
                            if removal.busy {
                                ProgressView().controlSize(.small)
                            }
                        }
                        .padding(.horizontal, Theme.Space.l)
                        .padding(.vertical, Theme.Space.m)
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .disabled(!removal.canTapButton(canRemove: canRemove))
                    .accessibilityIdentifier("machine.remove")
                    .card(padding: 0)
                }
            }
            .onChange(of: ref) { removal.reset() }
            .accessibleConfirmationDialog(
                MachineRemovalText.confirmTitle(name: name),
                isPresented: Bindable(removal).confirming,
                titleVisibility: .visible,
                hasCancel: true
            ) {
                Button(MachineRemovalText.actionTitle, role: .destructive) {
                    Task { await runRemoval(name: name) }
                }
                Button("Cancel", role: .cancel) {
                    removal.cancelConfirmation()
                }
            } message: {
                Text(MachineRemovalText.confirmMessage(name: name))
            }
        }
    }

    private func runRemoval(name: String) async {
        let outcome = await removal.confirmRemoval(name: name, canRemove: model.canRemoveMachine(ref)) {
            try await model.removeMachine(ref)
        }
        switch outcome {
        case .removed(let notice, let restartRequired):
            Haptics.success()
            model.toast = Toast(notice, style: .success)
            if !restartRequired || model.machine(ref) == nil {
                dismiss()
            }
        case .failed(let message):
            Haptics.error()
            model.toast = Toast(MachineRemovalText.failureToast(message), style: .error)
        case nil:
            break
        }
    }
}
