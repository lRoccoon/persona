import Foundation
import Testing
@testable import Persona
import PersonaWire

@MainActor
private final class RemovalGate<Value: Sendable> {
    private(set) var calls = 0
    private var continuation: CheckedContinuation<Value, Never>?

    func wait() async -> Value {
        calls += 1
        return await withCheckedContinuation { continuation in
            self.continuation = continuation
        }
    }

    var isWaiting: Bool { continuation != nil }

    func release(_ value: Value) {
        let pending = continuation
        continuation = nil
        pending?.resume(returning: value)
    }
}

@MainActor
struct RemovalPresentationTests {
    private let machinePath = "/api/v1/machines/box"
    private let conversationPath = "/api/v1/assistant/conversations/chat"

    private func row(_ id: String = "chat", group: String = "", fields: String = "") throws -> Session {
        var session = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"\#(id)","assistant":true\#(fields)}"#.utf8))
        session.group = group
        return session
    }

    private func fixture() throws -> (model: AppModel, hub: FakeHub, folder: URL, defaults: UserDefaults) {
        let hub = FakeHub(url: "https://first.invalid")
        let folder = FileManager.default.temporaryDirectory.appending(path: "removal-ui-" + UUID().uuidString)
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let registry = HubRegistry(hubs: [PairedHub(config: hub.client.config)])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        try #require(model.link("")).transportForTests = hub.client.transport
        return (model, hub, folder, defaults)
    }

    // MARK: - Paired computer removal presentation

    @Test func machineRemovalGatingHidesSectionWhenIneligible() {
        let controller = MachineRemovalController()
        #expect(!controller.canShowSection(canRemove: false))
        #expect(!controller.canShowButton(canRemove: false))
        #expect(!controller.canTapButton(canRemove: false))

        controller.requestConfirmation(canRemove: false)
        #expect(!controller.confirming)

        #expect(controller.canShowSection(canRemove: true))
        #expect(controller.canShowButton(canRemove: true))
        #expect(controller.canTapButton(canRemove: true))

        controller.requestConfirmation(canRemove: true)
        #expect(controller.confirming)

        controller.cancelConfirmation()
        #expect(!controller.confirming)
    }

    @Test func machineRemovalDisplayNameAndConfirmationCopy() {
        let named = Machine(id: "box-1", name: "  Studio Mac  ", kind: "link", online: true)
        let unnamed = Machine(id: "box-2", name: "   ", kind: "ssh", online: false)
        #expect(MachineRemovalText.displayName(for: named) == "Studio Mac")
        #expect(MachineRemovalText.displayName(for: unnamed) == "box-2")
        #expect(MachineRemovalText.confirmTitle(name: "Studio Mac").contains("Studio Mac"))
        #expect(MachineRemovalText.confirmMessage(name: "Studio Mac").contains("Studio Mac"))
        #expect(MachineRemovalText.removedNotice(name: "Studio Mac").contains("Studio Mac"))
        #expect(MachineRemovalText.removedRestartNotice(name: "Studio Mac").contains("Studio Mac"))
    }

    @Test func machineRemovalSuccessWithoutRestartClearsStateAndReturnsNotice() async {
        let controller = MachineRemovalController()
        controller.requestConfirmation(canRemove: true)
        let outcome = await controller.confirmRemoval(name: "Box", canRemove: true) {
            MachineRemoveResult(restartRequired: false)
        }
        #expect(outcome == .removed(notice: MachineRemovalText.removedNotice(name: "Box"), restartRequired: false))
        #expect(!controller.confirming)
        #expect(!controller.busy)
        #expect(controller.errorMessage == nil)
        #expect(controller.restartRequiredNotice == nil)
    }

    @Test func machineRemovalRestartRequiredKeepsNoticeAndBlocksRepeatRemoval() async {
        let controller = MachineRemovalController()
        controller.requestConfirmation(canRemove: true)
        let outcome = await controller.confirmRemoval(name: "Box", canRemove: true) {
            MachineRemoveResult(restartRequired: true)
        }
        let expectedNotice = MachineRemovalText.removedRestartNotice(name: "Box")
        #expect(outcome == .removed(notice: expectedNotice, restartRequired: true))
        #expect(controller.restartRequiredNotice == expectedNotice)
        #expect(controller.canShowSection(canRemove: false))
        #expect(!controller.canShowButton(canRemove: true))
        #expect(!controller.canTapButton(canRemove: true))

        controller.requestConfirmation(canRemove: true)
        #expect(!controller.confirming)
    }

    @Test func machineRemovalSurfacesLocalized409LinkSwitchErrorThroughAppModel() async throws {
        let f = try fixture()
        let box = Machine(id: "box", name: "Box", kind: "ssh", online: true)
        f.model.link("")?.received(HubHello(features: [RemovalRules.machineFeature]))
        f.model.replaceMachines("", [box])
        f.hub.on("DELETE", machinePath) { _ in
            throw APIError(status: 409, message: "Hub refusal", fields: ["code": "link_switch_in_progress"])
        }

        let controller = MachineRemovalController()
        controller.requestConfirmation(canRemove: f.model.canRemoveMachine(box.ref))
        #expect(controller.confirming)

        let outcome = await controller.confirmRemoval(name: box.name, canRemove: f.model.canRemoveMachine(box.ref)) {
            try await f.model.removeMachine(box.ref)
        }
        let expected = String(localized: "This computer is already switching to Persona Link.")
        #expect(outcome == .failed(message: expected))
        #expect(controller.errorMessage == expected)
        #expect(!controller.busy)
        #expect(controller.canShowSection(canRemove: false))
        #expect(f.model.machine(box.ref) != nil)

        controller.clearError()
        #expect(controller.errorMessage == nil)
    }

    @Test func machineRemovalBecomesUnavailableBeforeConfirmSurfacesError() async {
        let controller = MachineRemovalController()
        controller.requestConfirmation(canRemove: true)
        var called = false
        let outcome = await controller.confirmRemoval(name: "Box", canRemove: false) {
            called = true
            return MachineRemoveResult(restartRequired: false)
        }
        #expect(!called)
        #expect(outcome == .failed(message: RemovalError.machineUnavailable.localizedDescription))
        #expect(controller.errorMessage == RemovalError.machineUnavailable.localizedDescription)
    }

    @Test func machineRemovalPreventsConcurrentReentryWhileBusy() async {
        let controller = MachineRemovalController()
        let gate = RemovalGate<MachineRemoveResult>()

        let firstTask = Task {
            await controller.confirmRemoval(name: "Box", canRemove: true) {
                await gate.wait()
            }
        }

        while !gate.isWaiting { await Task.yield() }
        #expect(controller.busy)
        #expect(controller.canShowSection(canRemove: false))
        #expect(controller.canShowButton(canRemove: false))
        #expect(!controller.canTapButton(canRemove: true))

        controller.requestConfirmation(canRemove: true)
        #expect(!controller.confirming)

        let duplicate = await controller.confirmRemoval(name: "Box", canRemove: true) {
            await gate.wait()
        }
        #expect(duplicate == nil)
        #expect(gate.calls == 1)

        gate.release(MachineRemoveResult(restartRequired: false))
        let firstOutcome = await firstTask.value
        #expect(firstOutcome == .removed(notice: MachineRemovalText.removedNotice(name: "Box"), restartRequired: false))
        #expect(!controller.busy)
    }

    // MARK: - Assistant conversation permanent deletion presentation

    @Test func conversationDeleteCopyDistinguishesPermanentDeletionFromArchive() throws {
        let titled = try row("side", fields: #","title":"Weekly Review""#)
        let untitled = try row("blank", fields: #","title":"Claude Code""#)
        #expect(ConversationDeleteText.displayTitle(for: titled) == "Weekly Review")
        #expect(ConversationDeleteText.displayTitle(for: untitled) == String(localized: "New Chat [Quick Actions ea4b29]"))
        #expect(ConversationDeleteText.confirmTitle(for: titled).contains("Weekly Review"))
        #expect(!ConversationDeleteText.confirmMessage.isEmpty)
        #expect(ConversationDeleteText.confirmMessage != ConversationDeleteText.unavailableMessage)
    }

    @Test func conversationDeleteGatingMatchesRemovalRulesAndLeavesCodingAgentsUnaffected() async throws {
        let f = try fixture()
        f.hub.on("GET", "/api/v1/assistant", json: #"{"machine_id":"box","main":"main","background_supervisor":"bg","launcher":"claude","cwd":"/work","conversations":[],"timezone_picked":true}"#)
        await f.model.refreshAssistant()

        let ordinary = try row("side", fields: #","title":"Side Chat""#)
        let archived = try row("archived", fields: #","title":"Old Chat","archived":true"#)
        let main = try row("main", fields: #","title":"Main""#)
        let supervisor = try row("bg", fields: #","title":"Background""#)
        let working = try row("busy", fields: #","status":"working""#)
        let agent = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"agent-1","assistant":false,"status":"offline"}"#.utf8))

        // Without hub feature, assistant deletion is hidden while coding agent deletion remains independent.
        #expect(!f.model.canDeleteAssistantConversation(ordinary))
        #expect(!f.model.canDeleteAssistantConversation(archived))
        #expect(agent.canDelete)

        // With hub feature advertised, only eligible non-main, non-supervisor, non-busy assistant chats qualify.
        f.model.link("")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        #expect(f.model.canDeleteAssistantConversation(ordinary))
        #expect(f.model.canDeleteAssistantConversation(archived))
        #expect(!f.model.canDeleteAssistantConversation(main))
        #expect(!f.model.canDeleteAssistantConversation(supervisor))
        #expect(!f.model.canDeleteAssistantConversation(working))
        #expect(!f.model.canDeleteAssistantConversation(agent))
        #expect(agent.canDelete)
    }

    @Test func conversationDeleteConfirmsAfterDialogDismissAndFallsBackToRoutedMain() async throws {
        let f = try fixture()
        f.model.link("")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        f.hub.on("GET", "/api/v1/assistant", json: #"{"machine_id":"box","main_machine_id":"main-box","main":"main","background_supervisor":"bg","launcher":"claude","cwd":"/work","conversations":[],"timezone_picked":true}"#)
        f.hub.on("DELETE", conversationPath, json: #"{"ok":true,"deleted":true}"#)
        await f.model.refreshAssistant()

        let chat = try row("chat", fields: #","title":"Trip Plan""#)
        f.model.applySessions([chat.machineRef: [chat]])
        f.model.assistantCurrent = chat.key

        let controller = ConversationDeleteController()
        controller.requestConfirmation(for: chat, canDelete: f.model.canDeleteAssistantConversation(chat))
        #expect(controller.isPresented)

        // Simulate SwiftUI clearing isPresented before the destructive button's Task executes.
        controller.dismissConfirmation()
        #expect(!controller.isPresented)

        let outcome = await controller.confirmDelete(
            target: chat,
            latest: { f.model.latest($0) },
            isDeleted: { f.model.isDeletedConversation($0) },
            canDelete: { f.model.canDeleteAssistantConversation($0) },
            perform: { try await f.model.deleteAssistantConversation($0) }
        )

        #expect(outcome == .deleted(key: chat.key))
        #expect(!controller.isBusy)
        #expect(controller.errorMessage == nil)
        #expect(f.model.assistantCurrent == SessionKey(machineID: "main-box", sessionID: "main"))
        #expect(f.model.isDeletedConversation(chat.key))
    }

    @Test func conversationDeleteRefusesIfConversationBecameBusyBeforeConfirm() async throws {
        let f = try fixture()
        f.model.link("")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        let idle = try row("chat", fields: #","title":"Draft""#)
        let busy = try row("chat", fields: #","title":"Draft","status":"working""#)
        f.model.applySessions([idle.machineRef: [idle]])

        let controller = ConversationDeleteController()
        controller.requestConfirmation(for: idle, canDelete: f.model.canDeleteAssistantConversation(idle))
        #expect(controller.isPresented)

        // Conversation starts working while confirmation dialog is open.
        f.model.applySessions([busy.machineRef: [busy]])
        var called = false
        let outcome = await controller.confirmDelete(
            latest: { f.model.latest($0) },
            isDeleted: { f.model.isDeletedConversation($0) },
            canDelete: { f.model.canDeleteAssistantConversation($0) },
            perform: { _ in called = true }
        )

        #expect(!called)
        #expect(outcome == .failed(message: ConversationDeleteText.unavailableMessage))
        #expect(controller.errorMessage == ConversationDeleteText.unavailableMessage)
        #expect(!controller.isPresented)
    }

    @Test func conversationDeleteSurfacesHubRefusalAndClearsBusy() async throws {
        let f = try fixture()
        f.model.link("")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        let chat = try row("chat", fields: #","title":"Direction Lead""#)
        f.model.applySessions([chat.machineRef: [chat]])
        f.hub.on("DELETE", conversationPath) { _ in
            throw APIError(status: 400, message: "Protected direction lead", fields: ["code": "conversation_protected"])
        }

        let controller = ConversationDeleteController()
        controller.requestConfirmation(for: chat, canDelete: f.model.canDeleteAssistantConversation(chat))

        let outcome = await controller.confirmDelete(
            latest: { f.model.latest($0) },
            isDeleted: { f.model.isDeletedConversation($0) },
            canDelete: { f.model.canDeleteAssistantConversation($0) },
            perform: { try await f.model.deleteAssistantConversation($0) }
        )

        #expect(outcome == .failed(message: "Protected direction lead"))
        #expect(controller.errorMessage == "Protected direction lead")
        #expect(!controller.isBusy)
        #expect(!f.model.isDeletedConversation(chat.key))

        controller.clearError()
        #expect(controller.errorMessage == nil)
    }

    @Test func conversationDeleteReconcilesExternalDeletionWhileDialogIsOpen() throws {
        let f = try fixture()
        f.model.link("")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        let chat = try row("chat", fields: #","title":"Side Chat""#)
        f.model.applySessions([chat.machineRef: [chat]])

        let controller = ConversationDeleteController()
        controller.requestConfirmation(for: chat, canDelete: f.model.canDeleteAssistantConversation(chat))
        #expect(controller.isPresented)

        f.model.handle(.conversationDeleted(chat.key), group: "")
        controller.reconcileExternalDeletion { f.model.isDeletedConversation($0) }
        #expect(!controller.isPresented)
        #expect(controller.pending == nil)
    }

    @Test func conversationDeletePreventsConcurrentReentryWhileBusy() async throws {
        let chat = try row("chat", fields: #","title":"Side Chat""#)
        let other = try row("other", fields: #","title":"Other Chat""#)
        let controller = ConversationDeleteController()
        controller.requestConfirmation(for: chat, canDelete: true)

        let gate = RemovalGate<Void>()
        let firstTask = Task {
            await controller.confirmDelete(
                latest: { _ in chat },
                isDeleted: { _ in false },
                canDelete: { _ in true },
                perform: { _ in
                    await gate.wait()
                }
            )
        }

        while !gate.isWaiting { await Task.yield() }
        #expect(controller.isBusy)
        #expect(controller.isBusy(chat.key))
        #expect(!controller.isBusy(other.key))

        controller.requestConfirmation(for: other, canDelete: true)
        #expect(!controller.isPresented)

        let duplicate = await controller.confirmDelete(
            target: other,
            latest: { _ in other },
            isDeleted: { _ in false },
            canDelete: { _ in true },
            perform: { _ in await gate.wait() }
        )
        #expect(duplicate == nil)
        #expect(gate.calls == 1)

        gate.release(())
        let firstOutcome = await firstTask.value
        #expect(firstOutcome == .deleted(key: chat.key))
        #expect(!controller.isBusy)
    }
}
