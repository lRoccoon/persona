import Foundation
import Testing
@testable import Persona
import PersonaWire

/// One-stop `model_led` enablement bundle (#25033, Refs #24867): wire decoding & encoding, pure selection & apply
/// payload construction, already-`model_led` compact entry gating, and `AgentFollowUpModel` hub routing / older-hub fallback.
@MainActor
struct ModelLedBundleTests {
    private static let guidedState = #"""
    {"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
     "orchestration_policy":"guided",
     "agent_card_supervision":"main_only","task_lessons":false,"auto_supervision_mode":"all",
     "autopull_idle_directions":false,"supervision_batch_minutes":0}
    """#

    private static let modelLedState = #"""
    {"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
     "orchestration_policy":"model_led",
     "agent_card_supervision":"main_only","task_lessons":false,"auto_supervision_mode":"outcomes",
     "autopull_idle_directions":true,"supervision_batch_minutes":0}
    """#

    private static let samplePreviewJSON = #"""
    {
      "manager": "assistant",
      "current_policy": "guided",
      "target_policy": "model_led",
      "policy_already_met": false,
      "settings": [
        {"key":"agent_card_supervision","tool_key":"assistant.agent_card_supervision","current":"main_only","recommended":"supervised","value_kind":"enum","already_met":false,"default_checked":true},
        {"key":"task_lessons","tool_key":"assistant.task_lessons","current":"false","recommended":"true","value_kind":"bool","already_met":false,"default_checked":true},
        {"key":"auto_supervision_mode","tool_key":"assistant.auto_supervision_mode","current":"all","recommended":"all","value_kind":"enum","already_met":true,"default_checked":false},
        {"key":"autopull_idle_directions","tool_key":"assistant.autopull_idle_directions","current":"false","recommended":"true","value_kind":"bool","already_met":false,"default_checked":true},
        {"key":"supervision_batch_minutes","tool_key":"assistant.supervision_batch_minutes","current":"10","recommended":"15","value_kind":"minutes","already_met":false,"pinned":true,"default_checked":false}
      ],
      "directories": [
        {"key":"m1|/srv/app|edit","machine":"m1","machine_name":"Workstation","directory":"/srv/app","project":"App","online":true,"default_checked":true},
        {"key":"m2|/srv/archive|edit","machine":"m2","machine_name":"BackupBox","directory":"/srv/archive","online":false,"default_checked":false}
      ],
      "already_trusted_count": 2,
      "skipped_offline_count": 1
    }
    """#

    private static let allMetPreviewJSON = #"""
    {
      "manager": "assistant",
      "current_policy": "guided",
      "target_policy": "model_led",
      "policy_already_met": false,
      "settings": [
        {"key":"agent_card_supervision","tool_key":"assistant.agent_card_supervision","current":"supervised","recommended":"supervised","value_kind":"enum","already_met":true,"default_checked":false}
      ],
      "directories": [],
      "already_trusted_count": 1,
      "skipped_offline_count": 0
    }
    """#

    private final class Seen {
        var toasts: [Toast] = []
        var saved: [APIClient.AssistantState] = []
    }

    private func makePage(_ hub: FakeHub, shown: String? = nil, seen: Seen = Seen()) -> AgentFollowUpModel {
        AgentFollowUpModel(deps: .init(
            api: { hub.client.showing(shown) },
            held: { nil },
            saved: { seen.saved.append($0) },
            toast: { seen.toasts.append($0) }
        ))
    }

    private static func jsonObject(_ data: Data?) -> [String: Any] {
        data.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] } ?? [:]
    }

    // MARK: - Wire DTO Decoding & Encoding

    @Test func previewAndResultDecodeWithOptionalAndFutureFields() throws {
        let preview = try JSON.decoder.decode(ModelLedBundlePreview.self, from: Data(Self.samplePreviewJSON.utf8))
        #expect(preview.manager == "assistant")
        #expect(preview.currentPolicy == "guided")
        #expect(preview.targetPolicy == "model_led")
        #expect(!preview.policyAlreadyMet)
        #expect(preview.pendingSettings.map(\.key) == [.agentCardSupervision, .taskLessons, .autopullIdleDirections])
        #expect(preview.alreadyMetSettings.map(\.key) == [.autoSupervisionMode])
        #expect(preview.pinnedSettings.map(\.key) == [.supervisionBatchMinutes])
        #expect(preview.alreadyMetSettingsCount == 1)
        #expect(preview.pinnedSettingsCount == 1)
        #expect(preview.directories.count == 2)
        #expect(preview.directories[0].project == "App" && preview.directories[0].online && preview.directories[0].defaultChecked)
        #expect(preview.directories[1].project.isEmpty && !preview.directories[1].online && !preview.directories[1].defaultChecked)
        #expect(preview.alreadyTrustedCount == 2 && preview.skippedOfflineCount == 1)
        #expect(preview.hasPendingItems)

        // Unknown future setting key and value kind survive round-trip decoding without failing.
        let futureJSON = #"""
        {
          "manager": "assistant",
          "settings": [
            {"key":"future_flag","tool_key":"assistant.future_flag","current":"a","recommended":"b","value_kind":"custom_kind","already_met":false,"default_checked":true}
          ]
        }
        """#
        let future = try JSON.decoder.decode(ModelLedBundlePreview.self, from: Data(futureJSON.utf8))
        #expect(future.settings.first?.key == .unknown("future_flag"))
        #expect(future.settings.first?.valueKind == .unknown("custom_kind"))
        #expect(future.directories.isEmpty)
        #expect(ModelLedBundleText.settingTitle(.unknown("future_flag")) == "future_flag")

        // Apply request encodes exact wire snake_case keys and apply result decodes optional arrays safely.
        let req = ModelLedBundleApplyRequest(
            settingKeys: [.agentCardSupervision, .unknown("future_flag")],
            directoryKeys: ["m1|/srv/app|edit"]
        )
        let encoded = Self.jsonObject(try JSONEncoder().encode(req))
        #expect(encoded["setting_keys"] as? [String] == ["agent_card_supervision", "future_flag"])
        #expect(encoded["directory_keys"] as? [String] == ["m1|/srv/app|edit"])

        let resultJSON = #"""
        {
          "manager": "assistant",
          "orchestration_policy": "model_led",
          "agent_card_supervision": "supervised",
          "task_lessons": true,
          "auto_supervision_mode": "all",
          "autopull_idle_directions": true,
          "supervision_batch_minutes": 15,
          "applied_settings": ["agent_card_supervision", "task_lessons"],
          "added_trust_keys": ["m1|/srv/app|edit"]
        }
        """#
        let result = try JSON.decoder.decode(ModelLedBundleApplyResult.self, from: Data(resultJSON.utf8))
        #expect(result.orchestrationPolicy == "model_led")
        #expect(result.appliedSettings == [.agentCardSupervision, .taskLessons])
        #expect(result.skippedSettings.isEmpty)
        #expect(result.addedTrustKeys == ["m1|/srv/app|edit"])
        #expect(result.skippedTrustKeys.isEmpty)
    }

    // MARK: - Pure Selection & Apply Payload Logic

    @Test func selectionInitializesDefaultCheckedTogglesAndBuildsPayloads() throws {
        let preview = try JSON.decoder.decode(ModelLedBundlePreview.self, from: Data(Self.samplePreviewJSON.utf8))
        var selection = ModelLedBundleSelection(preview: preview)

        // Default selection picks default_checked pending settings and online directory; skips already_met, pinned, offline.
        #expect(selection.selectedSettings == [.agentCardSupervision, .taskLessons, .autopullIdleDirections])
        #expect(selection.selectedDirectories == ["m1|/srv/app|edit"])
        #expect(selection.selectedCount(for: preview) == 4)
        #expect(selection.canSubmitPrimary(for: preview))
        #expect(selection.showsModeOnlyEscapeHatch(for: preview))

        // Uncheck one setting and opt into the offline directory; server order is preserved in the request payload.
        selection.toggleSetting(.taskLessons)
        selection.toggleDirectory("m2|/srv/archive|edit")
        #expect(!selection.isSettingSelected(.taskLessons))
        #expect(selection.isDirectorySelected("m2|/srv/archive|edit"))
        let subset = selection.applyRequest(for: preview, modeOnly: false)
        #expect(subset.settingKeys == [.agentCardSupervision, .autopullIdleDirections])
        #expect(subset.directoryKeys == ["m1|/srv/app|edit", "m2|/srv/archive|edit"])
        #expect(selection.selectedCount(for: preview) == 4)

        // Explicit "Switch mode only" escape hatch always sends empty arrays regardless of checked items.
        let modeOnly = selection.applyRequest(for: preview, modeOnly: true)
        #expect(modeOnly.settingKeys.isEmpty && modeOnly.directoryKeys.isEmpty)

        // Unchecking everything during switch hides redundant escape hatch and keeps primary action enabled as mode-only.
        selection.toggleSetting(.agentCardSupervision)
        selection.toggleSetting(.autopullIdleDirections)
        selection.toggleDirectory("m1|/srv/app|edit")
        selection.toggleDirectory("m2|/srv/archive|edit")
        #expect(selection.selectedCount(for: preview) == 0)
        #expect(selection.canSubmitPrimary(for: preview))
        #expect(!selection.showsModeOnlyEscapeHatch(for: preview))

        // In tuning mode (policy_already_met == true), 0 selected disables primary apply and never shows mode-only hatch.
        var tuningPreview = preview
        tuningPreview.policyAlreadyMet = true
        #expect(!selection.canSubmitPrimary(for: tuningPreview))
        #expect(!selection.showsModeOnlyEscapeHatch(for: tuningPreview))
        selection.toggleSetting(.taskLessons)
        #expect(selection.canSubmitPrimary(for: tuningPreview))
        #expect(!selection.showsModeOnlyEscapeHatch(for: tuningPreview))
    }

    // MARK: - Already-Model-Led Entry Gating & Companion Count

    @Test func entryGatingAndUnmetCompanionCountMatchAssistantState() throws {
        #expect(!ModelLedBundle.isEntryShown(for: nil))
        #expect(ModelLedBundle.unmetCompanionCount(for: nil) == 0)

        let guided = try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(Self.guidedState.utf8))
        #expect(!ModelLedBundle.isEntryShown(for: guided))
        #expect(ModelLedBundle.unmetCompanionCount(for: guided) == 0)

        let modelLed = try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(Self.modelLedState.utf8))
        #expect(ModelLedBundle.isEntryShown(for: modelLed))
        // agent_card_supervision (main_only), task_lessons (false), auto_supervision_mode (outcomes), supervision_batch_minutes (0)
        #expect(ModelLedBundle.unmetCompanionCount(for: modelLed) == 4)

        // Legacy hub with auto_supervision_messages: false counts as unmet; omitted fields are never counted as unmet.
        let legacyModelLed = try JSON.decoder.decode(
            APIClient.AssistantState.self,
            from: Data(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"orchestration_policy":"model_led","auto_supervision_messages":false}"#.utf8)
        )
        #expect(ModelLedBundle.isEntryShown(for: legacyModelLed))
        #expect(ModelLedBundle.unmetCompanionCount(for: legacyModelLed) == 1)

        // All 5 companion settings at recommended values -> 0 unmet, entry still shown for newly bound project folders.
        let satisfied = try JSON.decoder.decode(
            APIClient.AssistantState.self,
            from: Data(#"""
            {"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"orchestration_policy":"model_led",
             "agent_card_supervision":"supervised","task_lessons":true,"auto_supervision_mode":"all",
             "autopull_idle_directions":true,"supervision_batch_minutes":15}
            """#.utf8)
        )
        #expect(ModelLedBundle.isEntryShown(for: satisfied))
        #expect(ModelLedBundle.unmetCompanionCount(for: satisfied) == 0)
    }

    // MARK: - Model Flows & Older-Hub Fallback

    @Test func switchingToModelLedOnOlderHubFallsBackToPlainPut() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: Self.guidedState)
        // Older hub has no /api/v1/assistant/settings/model-led-bundle route (FakeHub returns 404 by default).
        hub.on("PUT", "/api/v1/assistant") { _ in
            Data(Self.guidedState.replacingOccurrences(of: #""orchestration_policy":"guided""#, with: #""orchestration_policy":"model_led""#).utf8)
        }
        let seen = Seen()
        let page = makePage(hub, seen: seen)
        await page.load()
        await page.chooseOrchestrationPolicy("model_led")

        #expect(page.modelLedBundle == nil)
        #expect(page.state?.orchestrationPolicy == "model_led")
        #expect(hub.sent("GET", "/api/v1/assistant/settings/model-led-bundle").count == 1)
        #expect(hub.sent("PUT", "/api/v1/assistant").count == 1)
        #expect(seen.saved.count == 1)
        #expect(seen.toasts.isEmpty)
    }

    @Test func switchingWhenAlreadySatisfiedSkipsSheetAndFallsBackToPlainPut() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: Self.guidedState)
        hub.on("GET", "/api/v1/assistant/settings/model-led-bundle", json: Self.allMetPreviewJSON)
        hub.on("PUT", "/api/v1/assistant") { _ in
            Data(Self.guidedState.replacingOccurrences(of: #""orchestration_policy":"guided""#, with: #""orchestration_policy":"model_led""#).utf8)
        }
        let seen = Seen()
        let page = makePage(hub, seen: seen)
        await page.load()
        await page.chooseOrchestrationPolicy("model_led")

        #expect(page.modelLedBundle == nil)
        #expect(page.state?.orchestrationPolicy == "model_led")
        #expect(hub.sent("PUT", "/api/v1/assistant").count == 1)
        #expect(hub.sent("POST", "/api/v1/assistant/settings/model-led-bundle").isEmpty)
        #expect(seen.toasts.isEmpty)
    }

    @Test func switchingOpensSheetAppliesSelectedSubsetAndRoutesNamedManager() async throws {
        let workGuided = Self.guidedState.replacingOccurrences(of: #""manager":"assistant""#, with: #""manager":"work""#)
        let workPreview = Self.samplePreviewJSON.replacingOccurrences(of: #""manager": "assistant""#, with: #""manager": "work""#)
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: workGuided)
        hub.on("GET", "/api/v1/assistant/settings/model-led-bundle", json: workPreview)
        hub.on("POST", "/api/v1/assistant/settings/model-led-bundle") { _ in
            Data(#"""
            {"manager":"work","orchestration_policy":"model_led","agent_card_supervision":"supervised",
             "task_lessons":false,"auto_supervision_mode":"all","autopull_idle_directions":true,
             "supervision_batch_minutes":10,"applied_settings":["agent_card_supervision","autopull_idle_directions"],
             "added_trust_keys":["m1|/srv/app|edit","m2|/srv/archive|edit"]}
            """#.utf8)
        }
        let seen = Seen()
        let page = makePage(hub, shown: "work", seen: seen)
        await page.load()
        await page.chooseOrchestrationPolicy("model_led")

        // Sheet opens without mutating orchestrationPolicy yet.
        #expect(page.state?.orchestrationPolicy == "guided")
        let initialID = try #require(page.modelLedBundle?.id)
        #expect(hub.sent("PUT", "/api/v1/assistant").isEmpty)
        #expect(hub.sent("GET", "/api/v1/assistant/settings/model-led-bundle").first?.headers[APIClient.managerHeader] == "work")

        // Toggling keeps sheet identity stable and sends only the checked subset.
        page.toggleBundleSetting(.taskLessons)
        page.toggleBundleDirectory("m2|/srv/archive|edit")
        #expect(page.modelLedBundle?.id == initialID)

        await page.applyModelLedBundle(modeOnly: false)
        let posts = hub.sent("POST", "/api/v1/assistant/settings/model-led-bundle")
        #expect(posts.count == 1)
        #expect(posts.first?.headers[APIClient.managerHeader] == "work")
        let body = Self.jsonObject(posts.first?.body)
        #expect(body["setting_keys"] as? [String] == ["agent_card_supervision", "autopull_idle_directions"])
        #expect(body["directory_keys"] as? [String] == ["m1|/srv/app|edit", "m2|/srv/archive|edit"])

        #expect(page.modelLedBundle == nil)
        #expect(page.state?.orchestrationPolicy == "model_led")
        #expect(page.state?.agentCardSupervision == "supervised")
        #expect(page.state?.taskLessons == false)
        #expect(page.state?.autopullIdleDirections == true)
        #expect(page.state?.supervisionBatchMinutes == 10)
        #expect(seen.saved.count == 1)
        #expect(seen.toasts.map(\.style) == [.success])
    }

    @Test func switchModeOnlyEscapeHatchSendsEmptyLists() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: Self.guidedState)
        hub.on("GET", "/api/v1/assistant/settings/model-led-bundle", json: Self.samplePreviewJSON)
        hub.on("POST", "/api/v1/assistant/settings/model-led-bundle") { _ in
            Data(#"""
            {"manager":"assistant","orchestration_policy":"model_led","agent_card_supervision":"main_only",
             "task_lessons":false,"auto_supervision_mode":"all","autopull_idle_directions":false,
             "supervision_batch_minutes":0}
            """#.utf8)
        }
        let seen = Seen()
        let page = makePage(hub, seen: seen)
        await page.load()
        await page.chooseOrchestrationPolicy("model_led")
        #expect(page.modelLedBundle != nil)

        await page.applyModelLedBundle(modeOnly: true)
        let body = Self.jsonObject(hub.sent("POST", "/api/v1/assistant/settings/model-led-bundle").first?.body)
        #expect(body["setting_keys"] as? [String] == [])
        #expect(body["directory_keys"] as? [String] == [])
        #expect(page.modelLedBundle == nil)
        #expect(page.state?.orchestrationPolicy == "model_led")
        #expect(seen.toasts.map(\.style) == [.success])
    }

    @Test func applyFailureKeepsSheetOpenWithErrorAndLeavesPolicyUnchanged() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: Self.guidedState)
        hub.on("GET", "/api/v1/assistant/settings/model-led-bundle", json: Self.samplePreviewJSON)
        hub.on("POST", "/api/v1/assistant/settings/model-led-bundle") { _ in
            throw APIError(status: 503, message: "Store unavailable")
        }
        let seen = Seen()
        let page = makePage(hub, seen: seen)
        await page.load()
        await page.chooseOrchestrationPolicy("model_led")

        await page.applyModelLedBundle(modeOnly: false)
        #expect(page.state?.orchestrationPolicy == "guided")
        #expect(page.modelLedBundle != nil)
        #expect(page.modelLedBundle?.applying == false)
        #expect(page.modelLedBundle?.error?.contains("Store unavailable") == true)
        #expect(seen.saved.isEmpty)
        #expect(seen.toasts.map(\.style) == [.error])

        page.dismissModelLedBundle()
        #expect(page.modelLedBundle == nil)
    }

    @Test func openCompactEntryWhileAlreadyModelLedHandlesPendingAndAllMet() async throws {
        // Pending recommendations -> opens sheet in tuning mode.
        let pendingHub = FakeHub()
        pendingHub.on("GET", "/api/v1/assistant", json: Self.modelLedState)
        pendingHub.on(
            "GET",
            "/api/v1/assistant/settings/model-led-bundle",
            json: Self.samplePreviewJSON
                .replacingOccurrences(of: #""current_policy": "guided""#, with: #""current_policy": "model_led""#)
                .replacingOccurrences(of: #""policy_already_met": false"#, with: #""policy_already_met": true"#)
        )
        let pendingSeen = Seen()
        let pendingPage = makePage(pendingHub, seen: pendingSeen)
        await pendingPage.load()
        #expect(pendingPage.modelLedBundleEntryShown)
        #expect(pendingPage.unmetModelLedCompanionCount == 4)
        await pendingPage.openModelLedBundle()
        #expect(pendingPage.modelLedBundle?.preview.policyAlreadyMet == true)
        #expect(pendingSeen.toasts.isEmpty)

        // Older hub (404) or all-met preview -> shows info toast without error.
        let olderHub = FakeHub()
        olderHub.on("GET", "/api/v1/assistant", json: Self.modelLedState)
        let olderSeen = Seen()
        let olderPage = makePage(olderHub, seen: olderSeen)
        await olderPage.load()
        await olderPage.openModelLedBundle()
        #expect(olderPage.modelLedBundle == nil)
        #expect(olderSeen.toasts.map(\.style) == [.info])
    }

    @Test func switchingBackToGuidedSkipsBundlePreview() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: Self.modelLedState)
        hub.on("PUT", "/api/v1/assistant") { _ in
            Data(Self.modelLedState.replacingOccurrences(of: #""orchestration_policy":"model_led""#, with: #""orchestration_policy":"guided""#).utf8)
        }
        let page = makePage(hub)
        await page.load()
        await page.chooseOrchestrationPolicy("guided")

        #expect(hub.sent("GET", "/api/v1/assistant/settings/model-led-bundle").isEmpty)
        #expect(hub.sent("PUT", "/api/v1/assistant").count == 1)
        #expect(page.state?.orchestrationPolicy == "guided")
        #expect(!page.modelLedBundleEntryShown)
    }
}
