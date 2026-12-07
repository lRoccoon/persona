import Foundation
import PersonaWire

/// Companion setting key in the `model_led` enablement bundle (`GET`/`POST /api/v1/assistant/settings/model-led-bundle`, #24867, #25033).
/// Unknown future keys survive round-trip decoding without breaking older clients.
nonisolated enum ModelLedBundleSettingKey: Equatable, Hashable, Sendable, Codable {
    case agentCardSupervision
    case taskLessons
    case autoSupervisionMode
    case autopullIdleDirections
    case supervisionBatchMinutes
    case unknown(String)

    var rawValue: String {
        switch self {
        case .agentCardSupervision: return "agent_card_supervision"
        case .taskLessons: return "task_lessons"
        case .autoSupervisionMode: return "auto_supervision_mode"
        case .autopullIdleDirections: return "autopull_idle_directions"
        case .supervisionBatchMinutes: return "supervision_batch_minutes"
        case .unknown(let raw): return raw
        }
    }

    init(rawValue: String) {
        switch rawValue {
        case "agent_card_supervision": self = .agentCardSupervision
        case "task_lessons": self = .taskLessons
        case "auto_supervision_mode": self = .autoSupervisionMode
        case "autopull_idle_directions": self = .autopullIdleDirections
        case "supervision_batch_minutes": self = .supervisionBatchMinutes
        default: self = .unknown(rawValue)
        }
    }

    init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}

/// Value shape for one companion setting in `ModelLedBundleSettingItem`.
nonisolated enum ModelLedBundleValueKind: Equatable, Hashable, Sendable, Codable {
    case enumValue
    case bool
    case minutes
    case unknown(String)

    var rawValue: String {
        switch self {
        case .enumValue: return "enum"
        case .bool: return "bool"
        case .minutes: return "minutes"
        case .unknown(let raw): return raw
        }
    }

    init(rawValue: String) {
        switch rawValue {
        case "enum": self = .enumValue
        case "bool": self = .bool
        case "minutes": self = .minutes
        default: self = .unknown(rawValue)
        }
    }

    init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}

/// One companion setting item returned by `GET /api/v1/assistant/settings/model-led-bundle`.
nonisolated struct ModelLedBundleSettingItem: Codable, Equatable, Sendable, Identifiable {
    var key: ModelLedBundleSettingKey
    var toolKey: String
    var current: String
    var recommended: String
    var valueKind: ModelLedBundleValueKind
    var alreadyMet: Bool
    var pinned: Bool
    var defaultChecked: Bool

    var id: String { key.rawValue }

    init(
        key: ModelLedBundleSettingKey,
        toolKey: String = "",
        current: String = "",
        recommended: String = "",
        valueKind: ModelLedBundleValueKind = .enumValue,
        alreadyMet: Bool = false,
        pinned: Bool = false,
        defaultChecked: Bool = false
    ) {
        self.key = key
        self.toolKey = toolKey
        self.current = current
        self.recommended = recommended
        self.valueKind = valueKind
        self.alreadyMet = alreadyMet
        self.pinned = pinned
        self.defaultChecked = defaultChecked
    }

    private enum CodingKeys: String, CodingKey {
        case key
        case toolKey = "tool_key"
        case current
        case recommended
        case valueKind = "value_kind"
        case alreadyMet = "already_met"
        case pinned
        case defaultChecked = "default_checked"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = try c.decode(ModelLedBundleSettingKey.self, forKey: .key)
        toolKey = try c.decodeIfPresent(String.self, forKey: .toolKey) ?? ""
        current = try c.decodeIfPresent(String.self, forKey: .current) ?? ""
        recommended = try c.decodeIfPresent(String.self, forKey: .recommended) ?? ""
        valueKind = try c.decodeIfPresent(ModelLedBundleValueKind.self, forKey: .valueKind) ?? .unknown("")
        alreadyMet = try c.decodeIfPresent(Bool.self, forKey: .alreadyMet) ?? false
        pinned = try c.decodeIfPresent(Bool.self, forKey: .pinned) ?? false
        defaultChecked = try c.decodeIfPresent(Bool.self, forKey: .defaultChecked) ?? false
    }
}

/// One bound project directory candidate for `tasks.trust` returned by `GET /api/v1/assistant/settings/model-led-bundle`.
nonisolated struct ModelLedBundleDirectoryItem: Codable, Equatable, Sendable, Identifiable {
    var key: String
    var machine: String
    var machineName: String
    var directory: String
    var project: String
    var online: Bool
    var defaultChecked: Bool

    var id: String { key }

    init(
        key: String,
        machine: String,
        machineName: String = "",
        directory: String,
        project: String = "",
        online: Bool = false,
        defaultChecked: Bool = false
    ) {
        self.key = key
        self.machine = machine
        self.machineName = machineName
        self.directory = directory
        self.project = project
        self.online = online
        self.defaultChecked = defaultChecked
    }

    private enum CodingKeys: String, CodingKey {
        case key
        case machine
        case machineName = "machine_name"
        case directory
        case project
        case online
        case defaultChecked = "default_checked"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = try c.decode(String.self, forKey: .key)
        machine = try c.decodeIfPresent(String.self, forKey: .machine) ?? ""
        machineName = try c.decodeIfPresent(String.self, forKey: .machineName) ?? ""
        directory = try c.decodeIfPresent(String.self, forKey: .directory) ?? ""
        project = try c.decodeIfPresent(String.self, forKey: .project) ?? ""
        online = try c.decodeIfPresent(Bool.self, forKey: .online) ?? false
        defaultChecked = try c.decodeIfPresent(Bool.self, forKey: .defaultChecked) ?? false
    }
}

/// Preview payload returned by `GET /api/v1/assistant/settings/model-led-bundle`.
nonisolated struct ModelLedBundlePreview: Codable, Equatable, Sendable {
    var manager: String
    var currentPolicy: String
    var targetPolicy: String
    var policyAlreadyMet: Bool
    var settings: [ModelLedBundleSettingItem]
    var directories: [ModelLedBundleDirectoryItem]
    var alreadyTrustedCount: Int
    var skippedOfflineCount: Int

    init(
        manager: String = "",
        currentPolicy: String = "",
        targetPolicy: String = ModelLedBundle.targetPolicy,
        policyAlreadyMet: Bool = false,
        settings: [ModelLedBundleSettingItem] = [],
        directories: [ModelLedBundleDirectoryItem] = [],
        alreadyTrustedCount: Int = 0,
        skippedOfflineCount: Int = 0
    ) {
        self.manager = manager
        self.currentPolicy = currentPolicy
        self.targetPolicy = targetPolicy
        self.policyAlreadyMet = policyAlreadyMet
        self.settings = settings
        self.directories = directories
        self.alreadyTrustedCount = alreadyTrustedCount
        self.skippedOfflineCount = skippedOfflineCount
    }

    private enum CodingKeys: String, CodingKey {
        case manager
        case currentPolicy = "current_policy"
        case targetPolicy = "target_policy"
        case policyAlreadyMet = "policy_already_met"
        case settings
        case directories
        case alreadyTrustedCount = "already_trusted_count"
        case skippedOfflineCount = "skipped_offline_count"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        manager = try c.decodeIfPresent(String.self, forKey: .manager) ?? ""
        currentPolicy = try c.decodeIfPresent(String.self, forKey: .currentPolicy) ?? ""
        targetPolicy = try c.decodeIfPresent(String.self, forKey: .targetPolicy) ?? ModelLedBundle.targetPolicy
        policyAlreadyMet = try c.decodeIfPresent(Bool.self, forKey: .policyAlreadyMet) ?? false
        settings = try c.decodeIfPresent([ModelLedBundleSettingItem].self, forKey: .settings) ?? []
        directories = try c.decodeIfPresent([ModelLedBundleDirectoryItem].self, forKey: .directories) ?? []
        alreadyTrustedCount = try c.decodeIfPresent(Int.self, forKey: .alreadyTrustedCount) ?? 0
        skippedOfflineCount = try c.decodeIfPresent(Int.self, forKey: .skippedOfflineCount) ?? 0
    }

    var pendingSettings: [ModelLedBundleSettingItem] {
        settings.filter { !$0.alreadyMet && !$0.pinned }
    }

    var alreadyMetSettings: [ModelLedBundleSettingItem] {
        settings.filter(\.alreadyMet)
    }

    var pinnedSettings: [ModelLedBundleSettingItem] {
        settings.filter { $0.pinned && !$0.alreadyMet }
    }

    var alreadyMetSettingsCount: Int { alreadyMetSettings.count }

    var pinnedSettingsCount: Int { pinnedSettings.count }

    var hasPendingItems: Bool {
        !pendingSettings.isEmpty || !directories.isEmpty
    }
}

/// Request body for `POST /api/v1/assistant/settings/model-led-bundle`.
nonisolated struct ModelLedBundleApplyRequest: Codable, Equatable, Sendable {
    var settingKeys: [ModelLedBundleSettingKey]
    var directoryKeys: [String]

    init(settingKeys: [ModelLedBundleSettingKey] = [], directoryKeys: [String] = []) {
        self.settingKeys = settingKeys
        self.directoryKeys = directoryKeys
    }

    private enum CodingKeys: String, CodingKey {
        case settingKeys = "setting_keys"
        case directoryKeys = "directory_keys"
    }
}

/// Confirmed values returned by `POST /api/v1/assistant/settings/model-led-bundle`.
nonisolated struct ModelLedBundleApplyResult: Codable, Equatable, Sendable {
    var manager: String
    var orchestrationPolicy: String
    var agentCardSupervision: String
    var taskLessons: Bool
    var autoSupervisionMode: String
    var autopullIdleDirections: Bool
    var supervisionBatchMinutes: Int
    var appliedSettings: [ModelLedBundleSettingKey]
    var skippedSettings: [ModelLedBundleSettingKey]
    var addedTrustKeys: [String]
    var skippedTrustKeys: [String]

    init(
        manager: String = "",
        orchestrationPolicy: String = "",
        agentCardSupervision: String = "",
        taskLessons: Bool = false,
        autoSupervisionMode: String = "",
        autopullIdleDirections: Bool = false,
        supervisionBatchMinutes: Int = 0,
        appliedSettings: [ModelLedBundleSettingKey] = [],
        skippedSettings: [ModelLedBundleSettingKey] = [],
        addedTrustKeys: [String] = [],
        skippedTrustKeys: [String] = []
    ) {
        self.manager = manager
        self.orchestrationPolicy = orchestrationPolicy
        self.agentCardSupervision = agentCardSupervision
        self.taskLessons = taskLessons
        self.autoSupervisionMode = autoSupervisionMode
        self.autopullIdleDirections = autopullIdleDirections
        self.supervisionBatchMinutes = supervisionBatchMinutes
        self.appliedSettings = appliedSettings
        self.skippedSettings = skippedSettings
        self.addedTrustKeys = addedTrustKeys
        self.skippedTrustKeys = skippedTrustKeys
    }

    private enum CodingKeys: String, CodingKey {
        case manager
        case orchestrationPolicy = "orchestration_policy"
        case agentCardSupervision = "agent_card_supervision"
        case taskLessons = "task_lessons"
        case autoSupervisionMode = "auto_supervision_mode"
        case autopullIdleDirections = "autopull_idle_directions"
        case supervisionBatchMinutes = "supervision_batch_minutes"
        case appliedSettings = "applied_settings"
        case skippedSettings = "skipped_settings"
        case addedTrustKeys = "added_trust_keys"
        case skippedTrustKeys = "skipped_trust_keys"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        manager = try c.decodeIfPresent(String.self, forKey: .manager) ?? ""
        orchestrationPolicy = try c.decodeIfPresent(String.self, forKey: .orchestrationPolicy) ?? ""
        agentCardSupervision = try c.decodeIfPresent(String.self, forKey: .agentCardSupervision) ?? ""
        taskLessons = try c.decodeIfPresent(Bool.self, forKey: .taskLessons) ?? false
        autoSupervisionMode = try c.decodeIfPresent(String.self, forKey: .autoSupervisionMode) ?? ""
        autopullIdleDirections = try c.decodeIfPresent(Bool.self, forKey: .autopullIdleDirections) ?? false
        supervisionBatchMinutes = try c.decodeIfPresent(Int.self, forKey: .supervisionBatchMinutes) ?? 0
        appliedSettings = try c.decodeIfPresent([ModelLedBundleSettingKey].self, forKey: .appliedSettings) ?? []
        skippedSettings = try c.decodeIfPresent([ModelLedBundleSettingKey].self, forKey: .skippedSettings) ?? []
        addedTrustKeys = try c.decodeIfPresent([String].self, forKey: .addedTrustKeys) ?? []
        skippedTrustKeys = try c.decodeIfPresent([String].self, forKey: .skippedTrustKeys) ?? []
    }
}

/// Pure, testable selection state and payload construction for the `model_led` enablement bundle sheet.
nonisolated struct ModelLedBundleSelection: Equatable, Sendable {
    var selectedSettings: Set<ModelLedBundleSettingKey>
    var selectedDirectories: Set<String>

    init(selectedSettings: Set<ModelLedBundleSettingKey> = [], selectedDirectories: Set<String> = []) {
        self.selectedSettings = selectedSettings
        self.selectedDirectories = selectedDirectories
    }

    /// Initializes the selection with all default-checked unmet settings and default-checked (online) bound directories.
    init(preview: ModelLedBundlePreview) {
        self.selectedSettings = Set(preview.pendingSettings.filter(\.defaultChecked).map(\.key))
        self.selectedDirectories = Set(preview.directories.filter(\.defaultChecked).map(\.key))
    }

    mutating func toggleSetting(_ key: ModelLedBundleSettingKey) {
        if selectedSettings.contains(key) {
            selectedSettings.remove(key)
        } else {
            selectedSettings.insert(key)
        }
    }

    mutating func toggleDirectory(_ key: String) {
        if selectedDirectories.contains(key) {
            selectedDirectories.remove(key)
        } else {
            selectedDirectories.insert(key)
        }
    }

    func isSettingSelected(_ key: ModelLedBundleSettingKey) -> Bool {
        selectedSettings.contains(key)
    }

    func isDirectorySelected(_ key: String) -> Bool {
        selectedDirectories.contains(key)
    }

    /// Builds the ordered apply payload for `POST /api/v1/assistant/settings/model-led-bundle`.
    /// When `modeOnly` is true, sends empty lists so only `orchestration_policy = "model_led"` is applied.
    func applyRequest(for preview: ModelLedBundlePreview, modeOnly: Bool = false) -> ModelLedBundleApplyRequest {
        if modeOnly {
            return ModelLedBundleApplyRequest(settingKeys: [], directoryKeys: [])
        }
        let settingKeys = preview.pendingSettings
            .filter { selectedSettings.contains($0.key) }
            .map(\.key)
        let directoryKeys = preview.directories
            .filter { selectedDirectories.contains($0.key) }
            .map(\.key)
        return ModelLedBundleApplyRequest(settingKeys: settingKeys, directoryKeys: directoryKeys)
    }

    /// Number of currently checked actionable items (pending settings + candidate directories).
    func selectedCount(for preview: ModelLedBundlePreview) -> Int {
        let req = applyRequest(for: preview, modeOnly: false)
        return req.settingKeys.count + req.directoryKeys.count
    }

    /// Whether the primary action button is enabled. Switching mode is always submittable (even with 0 checked items,
    /// where the primary button acts as "Switch mode only"); tuning an already-`model_led` assistant needs at least 1 item.
    func canSubmitPrimary(for preview: ModelLedBundlePreview) -> Bool {
        if preview.policyAlreadyMet {
            return selectedCount(for: preview) > 0
        }
        return true
    }

    /// Whether the explicit secondary "Switch mode only" escape hatch button is shown alongside the primary apply button.
    func showsModeOnlyEscapeHatch(for preview: ModelLedBundlePreview) -> Bool {
        !preview.policyAlreadyMet && selectedCount(for: preview) > 0
    }
}

/// Pure gating and state-reconciliation helpers for the `model_led` enablement bundle (#24867, #25033).
nonisolated enum ModelLedBundle {
    static let targetPolicy = "model_led"
    static let recommendedAgentCardSupervision = "supervised"
    static let recommendedAutoSupervisionMode = "all"
    static let recommendedSupervisionBatchMinutes = 15

    /// Whether the compact bundle review entry is shown under Task Orchestration.
    /// Shown whenever the assistant is already in `model_led` mode so owners can review remaining companion settings
    /// or newly bound project trust directories without extra page-load network calls.
    static func isEntryShown(for state: APIClient.AssistantState?) -> Bool {
        state?.orchestrationPolicy == targetPolicy
    }

    /// Effective automatic supervision mode from `GET /api/v1/assistant`, falling back to the legacy boolean switch.
    static func effectiveAutoSupervisionMode(for state: APIClient.AssistantState) -> String? {
        if let mode = state.autoSupervisionMode, !mode.isEmpty {
            return mode
        }
        if let enabled = state.autoSupervisionMessages {
            return enabled ? recommendedAutoSupervisionMode : "off"
        }
        return nil
    }

    /// Counts how many of the 5 companion settings reported on `GET /api/v1/assistant` are not yet at their
    /// `model_led` recommended values, without making an extra network call on page load.
    static func unmetCompanionCount(for state: APIClient.AssistantState?) -> Int {
        guard let state, state.orchestrationPolicy == targetPolicy else { return 0 }
        var unmet = 0
        if let cards = state.agentCardSupervision, !cards.isEmpty, cards != recommendedAgentCardSupervision {
            unmet += 1
        }
        if state.taskLessons == false {
            unmet += 1
        }
        if let mode = effectiveAutoSupervisionMode(for: state), mode != recommendedAutoSupervisionMode {
            unmet += 1
        }
        if state.autopullIdleDirections == false {
            unmet += 1
        }
        if let batch = state.supervisionBatchMinutes, batch != recommendedSupervisionBatchMinutes {
            unmet += 1
        }
        return unmet
    }

    /// Reconciles the confirmed `ModelLedBundleApplyResult` back into the local `AssistantState`.
    static func apply(_ result: ModelLedBundleApplyResult, to state: inout APIClient.AssistantState) {
        if !result.orchestrationPolicy.isEmpty {
            state.orchestrationPolicy = result.orchestrationPolicy
        }
        if !result.agentCardSupervision.isEmpty {
            state.agentCardSupervision = result.agentCardSupervision
        }
        state.taskLessons = result.taskLessons
        if !result.autoSupervisionMode.isEmpty {
            state.autoSupervisionMode = result.autoSupervisionMode
            state.autoSupervisionMessages = result.autoSupervisionMode != "off"
        }
        state.autopullIdleDirections = result.autopullIdleDirections
        state.supervisionBatchMinutes = result.supervisionBatchMinutes
    }
}

nonisolated extension APIClient {
    /// Preview of the recommended `model_led` companion settings and bound project trust directories (#24867, #25033).
    /// Returns `nil` when an older hub responds with `404` so callers can fall back to a plain `PUT /api/v1/assistant`.
    func modelLedBundlePreview() async throws -> ModelLedBundlePreview? {
        do {
            return try await getDecodedOffMain("/api/v1/assistant/settings/model-led-bundle", as: ModelLedBundlePreview.self)
        } catch let error as APIError where error.status == 404 {
            return nil
        }
    }

    /// Atomically switches `orchestration_policy` to `model_led` and applies the selected companion settings and trust keys.
    func applyModelLedBundle(_ body: ModelLedBundleApplyRequest) async throws -> ModelLedBundleApplyResult {
        let data = try await request("POST", "/api/v1/assistant/settings/model-led-bundle", body: body)
        return try JSON.decoder.decode(ModelLedBundleApplyResult.self, from: data)
    }
}
