import SwiftUI

/// Localized copy for permanently deleting an assistant conversation (`assistant_conversation_delete`).
nonisolated enum ConversationDeleteText {
    static func displayTitle(for session: Session) -> String {
        let trimmed = session.title.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty || trimmed == "Claude Code"
            ? String(localized: "New Chat [Quick Actions ea4b29]")
            : trimmed
    }

    static var menuTitle: String { String(localized: "Delete Permanently…") }
    static var confirmActionTitle: String { String(localized: "Delete Permanently") }
    static var deletedToast: String { String(localized: "Deleted") }
    static var errorAlertTitle: String { String(localized: "Couldn't Delete Conversation") }
    static var unavailableMessage: String {
        String(localized: "This chat can't be deleted while it's working or waiting for a response.")
    }

    static func confirmTitle(for session: Session) -> String {
        let title = displayTitle(for: session)
        return String(localized: "Delete “\(title)” Permanently?")
    }

    static var confirmMessage: String {
        String(localized: "Unlike Archive, this permanently removes this chat and its messages from Persona and can't be undone. Linked tasks, agents, saved knowledge, and transcript files on the computer are kept.")
    }
}

/// Shared confirmation, busy, and error state for permanently deleting a non-main assistant conversation.
/// Kept trivial on `init` so `@State` initialization stays cheap (docs/apple/performance.md, P3).
@Observable
final class ConversationDeleteController {
    enum Outcome: Equatable {
        case deleted(key: SessionKey)
        case failed(message: String)
    }

    private(set) var pending: Session?
    private(set) var busyKey: SessionKey?
    var errorMessage: String?

    init() {}

    var isPresented: Bool { pending != nil }
    var isBusy: Bool { busyKey != nil }

    func isBusy(_ key: SessionKey) -> Bool { busyKey == key }

    func requestConfirmation(for session: Session, canDelete: Bool) {
        guard canDelete, busyKey == nil else { return }
        errorMessage = nil
        pending = session
    }

    func dismissConfirmation() {
        pending = nil
    }

    func clearError() {
        errorMessage = nil
    }

    /// Dismisses a pending confirmation if the conversation was deleted elsewhere while the dialog was open.
    func reconcileExternalDeletion(isDeleted: (SessionKey) -> Bool) {
        guard let target = pending, isDeleted(target.key) else { return }
        pending = nil
    }

    @discardableResult
    func confirmDelete(
        target explicit: Session? = nil,
        latest: (SessionKey) -> Session?,
        isDeleted: (SessionKey) -> Bool,
        canDelete: (Session) -> Bool,
        perform: (Session) async throws -> Void
    ) async -> Outcome? {
        guard let target = explicit ?? pending else { return nil }
        if pending?.key == target.key { pending = nil }
        if isDeleted(target.key) {
            return .deleted(key: target.key)
        }
        guard busyKey == nil else { return nil }
        let current = latest(target.key) ?? target
        guard canDelete(current) else {
            let unavailable = ConversationDeleteText.unavailableMessage
            errorMessage = unavailable
            return .failed(message: unavailable)
        }
        busyKey = target.key
        errorMessage = nil
        defer {
            if busyKey == target.key { busyKey = nil }
        }
        do {
            try await perform(current)
            return .deleted(key: target.key)
        } catch {
            if error.isCancellation { return nil }
            let reason = error.shown ?? error.localizedDescription
            errorMessage = reason
            return .failed(message: reason)
        }
    }
}

/// Presents the destructive permanent-deletion confirmation dialog and error alert for an assistant conversation.
struct ConfirmPermanentConversationDelete: ViewModifier {
    @Environment(AppModel.self) private var model
    let controller: ConversationDeleteController
    var onDeleted: (SessionKey) -> Void = { _ in }

    func body(content: Content) -> some View {
        let externallyDeleted = controller.pending.map { model.isDeletedConversation($0.key) } ?? false
        content
            .onChange(of: externallyDeleted) { _, deleted in
                if deleted {
                    controller.reconcileExternalDeletion { model.isDeletedConversation($0) }
                }
            }
            .accessibleConfirmationDialog(
                controller.pending.map { ConversationDeleteText.confirmTitle(for: $0) } ?? "",
                isPresented: Binding(
                    get: { controller.isPresented },
                    set: { if !$0 { controller.dismissConfirmation() } }
                ),
                titleVisibility: .visible,
                hasCancel: true,
                presenting: controller.pending
            ) { session in
                Button(ConversationDeleteText.confirmActionTitle, role: .destructive) {
                    Task { await runDelete(session) }
                }
                Button("Cancel", role: .cancel) {
                    controller.dismissConfirmation()
                }
            } message: { _ in
                Text(ConversationDeleteText.confirmMessage)
            }
            .alert(
                ConversationDeleteText.errorAlertTitle,
                isPresented: Binding(
                    get: { controller.errorMessage != nil },
                    set: { if !$0 { controller.clearError() } }
                )
            ) {
                Button("OK", role: .cancel) { controller.clearError() }
            } message: {
                if let message = controller.errorMessage {
                    Text(message)
                }
            }
    }

    private func runDelete(_ session: Session) async {
        let outcome = await controller.confirmDelete(
            target: session,
            latest: { model.latest($0) },
            isDeleted: { model.isDeletedConversation($0) },
            canDelete: { model.canDeleteAssistantConversation($0) },
            perform: { try await model.deleteAssistantConversation($0) }
        )
        switch outcome {
        case .deleted(let key):
            Haptics.tap()
            model.toast = Toast(ConversationDeleteText.deletedToast, style: .success)
            onDeleted(key)
        case .failed:
            Haptics.error()
        case nil:
            break
        }
    }
}

extension View {
    func confirmPermanentDelete(
        _ controller: ConversationDeleteController,
        onDeleted: @escaping (SessionKey) -> Void = { _ in }
    ) -> some View {
        modifier(ConfirmPermanentConversationDelete(controller: controller, onDeleted: onDeleted))
    }
}
