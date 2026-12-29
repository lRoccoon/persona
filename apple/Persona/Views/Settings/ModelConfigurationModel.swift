import Foundation
import Observation

/// Whose model settings a page edits: the current assistant's (Settings' Models and what links there from its pages), or
/// the default assistant's, for what runs on it whichever assistant is current (translation, voice calls, the inbox's
/// triage).
nonisolated enum ModelSettingsOwner: Equatable, Sendable {
    case current, defaultAssistant
    /// Manager `id`'s, whichever assistant is current: what runs on that manager (its voice extension's use, #21994).
    case manager(String)

    /// The client a page of this owner's sends with, made from the app's: the current assistant's as that client names
    /// it (none for the default's), the default assistant's, naming none, or the named manager's.
    func client(_ api: APIClient) -> APIClient {
        switch self {
        case .current: api.manager(api.managerID ?? api.shownManager)
        case .defaultAssistant: api.manager(nil)
        case .manager(let id): api.manager(id)
        }
    }

    /// The voice model's use (`plugin.<id>`) of the voice extension on `manager` (`VoiceAvailability.manager(of:defaultID:)`),
    /// as its calls read it: the default assistant's for nil, else that manager's.
    static func voice(_ manager: String?) -> ModelSettingsOwner {
        manager.flatMap { $0.isEmpty ? nil : .manager($0) } ?? .defaultAssistant
    }
}

/// One source of model choices: the hub's purposes, bindings and effective values.
@Observable final class ModelConfigurationModel {
    struct Deps {
        var api: () -> APIClient?
        var updated: () async -> Void = {}

        static var live: Deps {
            let app = AppModel.shared
            // A saved use moves the pickers' 「默认：…」 too: they read the machines' launchers again.
            let scope = AssistantSettingsRequestScope(app)
            return .init(api: { scope.api(app) }, updated: { app.launcherDefaultsChanged(); await app.refreshAssistant() })
        }
    }

    private(set) var purposes: [ModelPurpose] = []
    private(set) var providers: [ModelProvider] = []
    private(set) var switchAllSupported = false
    private(set) var overridesRevision: String? = nil
    private(set) var purpose: ModelPurpose?
    private(set) var loaded = false
    private(set) var loading = false
    private(set) var saving = false
    private(set) var resettingPurposeID: String? = nil
    private(set) var error: String?
    private(set) var conflict = false
    var draft: ModelBinding = .empty
    struct CandidateRow: Identifiable {
        let id = UUID()
        var choice: ModelCandidateSelection.Choice
    }
    var candidateMode = "extension"
    var candidateRows: [CandidateRow] = []
    private(set) var candidateProviders: [ModelProvider] = []
    private(set) var providerOptionLabels: [String: String] = [:]
    @ObservationIgnored private let customDeps: Deps?
    @ObservationIgnored private lazy var deps: Deps = customDeps ?? .live
    @ObservationIgnored private var loadedPurposeID: String?
    @ObservationIgnored private(set) var requestAPI: APIClient?
    /// Whose model settings the page edits (`ModelSettingsOwner`); its page sets it before the first request, which keeps
    /// the client (`requestAPI`).
    @ObservationIgnored var owner: ModelSettingsOwner = .current

    init(deps: Deps? = nil) { self.customDeps = deps }

    var dirty: Bool { purpose.map { draft != $0.override || candidateChange != nil } ?? false }

    private static func directProviders(in detail: ModelPurposeDetail) -> [ModelProvider] {
        guard let policy = detail.purpose.extensionCandidates, let ids = detail.purpose.providerIDs else { return [] }
        let allowed = Set(ids)
        let directIDs = policy.directProviderIDs.map { Set($0) }
        return detail.providers.filter { p in
            guard allowed.contains(p.id), p.hidden != true else { return false }
            if let directIDs { return directIDs.contains(p.id) }
            return p.id.hasPrefix("launcher.") && p.hasKey == true &&
                (p.kind == "api" || p.kind == "launcher" && (p.api == nil || p.api == "" || p.api == "messages"))
        }
    }

    private var candidateChange: ModelCandidateSelection? {
        guard let original = purpose?.extensionCandidates?.selection else { return nil }
        let choices = candidateMode == "custom" ? candidateRows.map {
            ModelCandidateSelection.Choice(provider: $0.choice.provider, model: Self.trim($0.choice.model) ?? "")
        } : []
        let selection = ModelCandidateSelection(mode: candidateMode, custom: choices)
        return selection == original ? nil : selection
    }

    var hasDuplicateCandidates: Bool { candidateChange?.hasDuplicates == true }

    var validCandidateChange: Bool {
        guard let change = candidateChange else { return true }
        guard let policy = purpose?.extensionCandidates, policy.modes.contains(change.mode) else { return false }
        guard change.mode == "custom" else { return change.mode == "extension" || change.mode == "off" }
        let allowed = Set(candidateProviders.map(\.id))
        return !change.custom.isEmpty && change.custom.count <= policy.most && !change.hasDuplicates &&
            change.custom.allSatisfy { allowed.contains($0.provider) }
    }

    func addCandidate() {
        guard let policy = purpose?.extensionCandidates, candidateMode == "custom", candidateRows.count < policy.most else { return }
        let providers = candidateProviders
        let next = providers.first { provider in
            !candidateRows.contains { $0.choice.provider == provider.id && $0.choice.model.isEmpty }
        }
        if let provider = next ?? providers.first { candidateRows.append(.init(choice: .init(provider: provider.id, model: ""))) }
    }

    func moveCandidate(_ id: UUID, by offset: Int) {
        guard let from = candidateRows.firstIndex(where: { $0.id == id }), candidateRows.indices.contains(from + offset) else { return }
        let row = candidateRows.remove(at: from)
        candidateRows.insert(row, at: from + offset)
    }

    private func accept(_ detail: ModelPurposeDetail) {
        var detail = detail
        // Legacy Plan and unknown Inbox values behave as default on the hub; do not present them as a valid current choice.
        if detail.purpose.id == "inbox.agent", let mode = detail.purpose.override.permissionMode,
           mode == "plan" || !SessionModes.permissionModes.contains(where: { $0.id == mode }) {
            detail.purpose.override.permissionMode = nil
        }
        purpose = detail.purpose
        providers = detail.providers
        candidateProviders = Self.directProviders(in: detail)
        draft = detail.purpose.override
        providerOptionLabels = ModelProviderLabels.optionLabels(candidates)
        draft.orchestrator = draft.orchestrator?.normalized()
        let selection = detail.purpose.extensionCandidates?.selection
        candidateMode = selection?.mode ?? "extension"
        candidateRows = selection?.custom.map { CandidateRow(choice: $0) } ?? []
    }

    var categories: [ModelPurpose] { purposes.filter { $0.uses != nil } }
    var independentPurposes: [ModelPurpose] {
        purposes.filter { $0.uses == nil && $0.categoryID != nil && $0.categoryID != $0.id && $0.hasWritableFields }
    }

    var isLarkAgent: Bool { purpose?.id == "lark.agent" }
    var isInboxAgent: Bool { purpose?.id == "inbox.agent" }

    /// The value the hub actually applies. An untouched AI twin never displays the parent Agents' permission as its own.
    static func permissionModeInEffect(_ p: ModelPurpose) -> String? {
        guard p.kind == "launcher" else { return nil }
        if p.id == "inbox.agent" {
            guard let mode = p.override.permissionMode, mode != "plan",
                  SessionModes.permissionModes.contains(where: { $0.id == mode }) else { return "default" }
            return mode
        }
        return p.effective.permissionMode
    }

    var permissionModeInEffect: String? { purpose.map(Self.permissionModeInEffect) ?? nil }

    /// The selected launcher's modes. A custom list replaces the standard set; runtimes without modes offer no picker.
    var permissionModes: [SessionModes.Option] {
        guard let purpose, purpose.supports("permission_mode") else { return [] }
        let id = draft.provider ?? purpose.effective.provider
        let provider = providers.first { $0.id == id }
        let modes: [SessionModes.Option]
        if let listed = provider?.permissionModes, !listed.isEmpty {
            guard listed.count >= 2 else { return [] }
            modes = listed.map(SessionModes.listedOption)
        } else {
            let agent = provider?.agent ?? Self.providerAgent(provider)
            if ["omp", "traex", "pi"].contains(agent) { return [] }
            if agent == "cursor" {
                modes = SessionModes.assistantModes.filter { $0.id != "auto" }
            } else {
                modes = SessionModes.assistantModes
            }
        }
        return isInboxAgent ? modes.filter { $0.id != "plan" } : modes
    }

    private static func providerAgent(_ provider: ModelProvider?) -> String {
        switch provider?.id ?? "" {
        case "launcher.codex": "codex"
        case "launcher.agy": "agy"
        case "launcher.cursor": "cursor"
        case "launcher.omp": "omp"
        case "launcher.traex": "traex"
        default: "claude"
        }
    }

    var permissionModeDefaultLabel: String {
        isInboxAgent ? String(localized: "Default Permissions") : String(localized: "Default [Model Configuration View a44f9f]")
    }

    var permissionModeHint: String? {
        guard purpose?.supports("permission_mode") == true else { return nil }
        if isInboxAgent {
            return String(localized: "Only the AI twin's own choice applies. Default permissions asks before edits or commands. New chats and stopped chats use the choice when they resume; a running chat keeps its current mode.")
        }
        guard let mode = draft.permissionMode else { return nil }
        return SessionModes.assistantModes.first { $0.id == mode }?.detail
    }

    /// A use of Agents the hub lets the user set apart: fields of its own, following Agents while empty. That is the
    /// Inbox's AI twin, and Lark /agent on a hub from before #25947, whose catalog still lists it under agent.new; a
    /// current hub lists Lark /agent under Conversation defaults (`followsConversationDefaults`).
    static func followsAgents(_ p: ModelPurpose) -> Bool {
        p.parent == "agent.new" && p.hasWritableFields
    }

    static func followsConversationDefaults(_ p: ModelPurpose) -> Bool {
        p.id == "lark.agent" && p.parent == "assistant" && p.hasWritableFields
    }

    var isAgentsOverride: Bool { purpose.map(Self.followsAgents) ?? false }

    /// The background supervisor's use (#5083, docs/assistant/model-config.md): a hub since #5806 lists it in the
    /// catalog, and the list reads it there. A hub before that leaves it out and answers for it by its own id, so the
    /// list asks for it apart; a hub from before the use has none (404) and lists none.
    static let supervise = "assistant.supervise"

    /// The catalog lacks the use (`supervise`): only then is it asked for by its id.
    static func asksApart(_ catalog: [ModelPurpose]) -> Bool { !catalog.contains { $0.id == supervise } }

    /// The background supervisor's use with fields of its own: it follows Main Chat while they are empty.
    static func followsMainChat(_ p: ModelPurpose) -> Bool { p.id == supervise && p.hasWritableFields }

    var isMainChatOverride: Bool { purpose.map(Self.followsMainChat) ?? false }

    /// A use set apart from its category (Agents or Main Chat), which it follows while its own fields are empty.
    static func followsCategory(_ p: ModelPurpose) -> Bool { followsAgents(p) || followsMainChat(p) || followsConversationDefaults(p) }

    /// What the shown use follows while its fields are empty; nil for a category.
    var followLabel: String? {
        if isMainChatOverride { return String(localized: "Follow Main Chat") }
        if let purpose, Self.followsConversationDefaults(purpose) { return String(localized: "Follow Conversation defaults") }
        return isAgentsOverride ? String(localized: "Follow Agents") : nil
    }

    func inheritanceStatus(_ p: ModelPurpose) -> String {
        guard p.override.isEmpty else { return String(localized: "Separately configured") }
        if Self.followsConversationDefaults(p) { return String(localized: "Follow Conversation defaults") }
        return Self.followsMainChat(p) ? String(localized: "Follow Main Chat") : String(localized: "Follow Agents")
    }

    nonisolated static func hasChildOverride(_ p: ModelPurpose) -> Bool {
        guard let parent = p.parent?.trimmingCharacters(in: .whitespacesAndNewlines), !parent.isEmpty,
              p.fields == nil || p.hasWritableFields else { return false }
        let o = p.override
        return !(o.provider?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
            || !(o.model?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
            || !(o.effort?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
            || !(o.orchestrator?.isEmpty ?? true)
            || !(o.permissionMode?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
    }

    var pinnedChildOverrides: [ModelPurpose] {
        purposes.filter(Self.hasChildOverride)
    }

    func followTargetLabel(for purpose: ModelPurpose, activeProfileName: String?) -> String {
        guard let parentID = Self.trim(purpose.parent) else {
            return String(localized: "Follow scheme [Model Configuration]")
        }
        let parentName: String = switch parentID {
        case "assistant":
            String(localized: "New Persona chats [Model Configuration]")
        case "agent.new":
            EffectiveOverviewEntry.Slot.newAgent.title
        default:
            purposes.first { $0.id == parentID }?.name ?? parentID
        }
        if let scheme = Self.trim(activeProfileName) {
            return String(localized: "Follow \(parentName) (\(scheme)) [Model Configuration]")
        }
        return String(localized: "Follow \(parentName) [Model Configuration]")
    }

    struct EffectiveOverviewEntry: Identifiable, Equatable, Sendable {
        enum Slot: String, Sendable {
            case mainChat = "main_chat"
            case scheduled = "scheduled"
            case newAgent = "new_agent"
            case background = "background"

            var title: String {
                switch self {
                case .mainChat: String(localized: "Main Chat")
                case .scheduled: String(localized: "Scheduled Tasks [Model Overview]")
                case .newAgent: String(localized: "New Agent [Model Overview]")
                case .background: String(localized: "Background [Model Overview]")
                }
            }
        }

        var id: String { slot.rawValue }
        var slot: Slot
        var purpose: ModelPurpose?
        var resolvedText: String
        var originLabel: String?
        var pinned: Bool
    }

    func effectiveOverviewSummary(_ p: ModelPurpose?) -> String {
        guard let p else { return "" }
        let er = p.effectiveResolved
        let resolvedProvider = ModelProfilesLogic.trim(er?.providerName)
            ?? (ModelProfilesLogic.trim(er?.provider) ?? ModelProfilesLogic.trim(p.effective.provider))
                .map { ModelProfilesLogic.providerDisplayName($0, providers: providers) }
        let resolvedModelID = ModelProfilesLogic.trim(er?.model) ?? ModelProfilesLogic.trim(p.effective.model)
        let resolvedModel = Self.resolvedModelDisplay(er) ?? ModelProfilesLogic.trim(p.effective.model)
        let isOrch = OrchestratorModelLogic.isOrchestratorModelID(resolvedModelID)
        let resolvedEffort = isOrch ? nil : (ModelProfilesLogic.trim(er?.effort) ?? ModelProfilesLogic.trim(p.effective.effort))
            .flatMap(Self.resolvedEffortDisplay)
        let orchSummary = isOrch ? ModelProfilesLogic.trim(OrchestratorModelLogic.formatSummary(er?.orchestrator ?? p.effective.orchestrator)) : nil
        let summary = [resolvedProvider, resolvedModel, resolvedEffort, orchSummary].compactMap { $0 }.joined(separator: " · ")
        if !summary.isEmpty { return summary }
        return p.effective.provider == nil ? String(localized: "Not set up") : String(localized: "Default [Prompt Composer 844b8c]")
    }

    func effectiveOverviewItems(roleCatalog: ModelRoles? = nil) -> [EffectiveOverviewEntry] {
        let assistant = purposes.first { $0.id == "assistant" }
        let mainChat = purposes.first { $0.id == "assistant.main" } ?? assistant
        let scheduled = purposes.first { $0.id == "schedule" } ?? assistant
        let newAgent = purposes.first { $0.id == "agent.new" }
        let background = purposes.first { $0.id == "kb" } ?? purposes.first { $0.id == "inbox.triage" }

        func make(_ slot: EffectiveOverviewEntry.Slot, _ p: ModelPurpose?) -> EffectiveOverviewEntry {
            EffectiveOverviewEntry(
                slot: slot,
                purpose: p,
                resolvedText: effectiveOverviewSummary(p),
                originLabel: p?.effectiveResolved?.originLabel.flatMap { ModelProfilesLogic.trim($0) },
                pinned: p.map(Self.hasChildOverride) ?? false
            )
        }

        var entries = [make(.mainChat, mainChat), make(.scheduled, scheduled)]
        if roleCatalog?.supportsRoleDispatch != true {
            entries.append(make(.newAgent, newAgent))
        }
        entries.append(make(.background, background))
        return entries
    }

    var activeModelForDraft: String? {
        guard let purpose else { return nil }
        if let model = Self.trim(draft.model) { return model }
        if draft.provider == nil {
            return Self.trim(purpose.effective.model) ?? Self.trim(purpose.effectiveResolved?.model)
        }
        return Self.trim(providers.first(where: { $0.id == draft.provider })?.model)
    }

    var supportsOrchestrator: Bool {
        guard let purpose, purpose.kind == "launcher", purpose.supports("model") else { return false }
        let id = draft.provider ?? purpose.effective.provider
        let provider = providers.first { $0.id == id }
        let isAgy = id == "launcher.agy" || provider?.agent == "agy" || Self.providerAgent(provider) == "agy"
        return isAgy && OrchestratorModelLogic.isOrchestratorModelID(activeModelForDraft)
    }

    /// Launchers translate effort to their runtime; direct API calls still require Responses.
    var allowsEffort: Bool {
        guard let purpose, purpose.supports("effort"), !supportsOrchestrator else { return false }
        let id = draft.provider ?? purpose.effective.provider
        guard let provider = providers.first(where: { $0.id == id }) else { return true }
        return purpose.kind == "launcher" || provider.kind != "api" || provider.api == "responses"
    }

    enum OriginJumpTarget: Equatable {
        case purpose(String)
        case agent(AgentSettingsKind)
        case providers

        var buttonTitle: String {
            switch self {
            case .purpose: String(localized: "Open source setting")
            case .agent(.codex): String(localized: "Open Codex settings")
            case .agent(.claude): String(localized: "Open Claude Code settings")
            case .agent(.agy): String(localized: "Open Antigravity settings")
            case .providers: String(localized: "Open Model providers")
            }
        }
    }

    static func parseOriginJumpTarget(_ raw: String?) -> OriginJumpTarget? {
        guard let raw else { return nil }
        if raw == "providers" { return .providers }
        if raw.hasPrefix("purpose:") {
            let id = String(raw.dropFirst("purpose:".count))
            return id.isEmpty ? nil : .purpose(id)
        }
        switch raw {
        case "agent:codex": return .agent(.codex)
        case "agent:claude": return .agent(.claude)
        case "agent:agy": return .agent(.agy)
        default: return nil
        }
    }

    nonisolated static func resolvedModelDisplay(_ resolved: ResolvedBinding?) -> String? {
        guard let resolved else { return nil }
        let model = resolved.model?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let name = resolved.modelName?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !name.isEmpty, !model.isEmpty, name != model {
            return "\(name) (\(model))"
        }
        if !name.isEmpty { return name }
        return model.isEmpty ? nil : model
    }

    nonisolated static func resolvedEffortDisplay(_ effort: String?) -> String? {
        guard let trimmed = effort?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        if trimmed == "off" { return String(localized: "Off") }
        return SessionModes.effortLabel(trimmed) ?? trimmed
    }

    static func resolvedDefaultEffort(for modelID: String?, in list: LauncherModels?, resolved: ResolvedBinding?) -> String? {
        let trimmed = modelID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if let models = list?.models, !models.isEmpty {
            let target = !trimmed.isEmpty ? trimmed : (resolved?.model?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "")
            let row: AgentModel? = if !target.isEmpty {
                models.first(where: { $0.id == target }) ?? models.first(where: { $0.resolved == target })
            } else {
                models.first(where: \.isDefault)
            }
            if let def = row?.defaultEffort?.trimmingCharacters(in: .whitespacesAndNewlines), !def.isEmpty {
                return def
            }
        }
        if let local = list?.localDefault?.effort?.trimmingCharacters(in: .whitespacesAndNewlines), !local.isEmpty {
            return local
        }
        if let res = resolved?.effort?.trimmingCharacters(in: .whitespacesAndNewlines), !res.isEmpty {
            return res
        }
        return nil
    }

    static func filteredEffortLevels(
        for modelID: String?,
        in list: LauncherModels?,
        resolved: ResolvedBinding?,
        currentEffort: String?,
        allowOff: Bool = false,
        fallbackEfforts: [String]? = nil
    ) -> [String] {
        var base: [String]? = nil
        let trimmed = modelID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if list?.effortRule == "none" {
            base = []
        } else if let models = list?.models, !models.isEmpty {
            let target = !trimmed.isEmpty ? trimmed : (resolved?.model?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "")
            let row: AgentModel? = if !target.isEmpty {
                models.first(where: { $0.id == target })
                    ?? models.first(where: { ($0.aliases ?? []).contains(target) })
                    ?? models.first(where: { $0.resolved == target })
            } else {
                models.first(where: \.isDefault)
            }
            if let opts = row?.effortOptions {
                base = opts.map(\.id)
            } else if let efforts = row?.efforts, !efforts.isEmpty {
                base = efforts
            } else if list?.effortRule == "listed" {
                base = []
            }
        } else if list?.effortRule == "listed" {
            base = []
        }
        if base == nil, let fallback = resolved?.modelEfforts, !fallback.isEmpty {
            base = fallback
        }
        var levels = base ?? fallbackEfforts ?? SessionModes.startEffortLevels.map(\.id)
        if allowOff && !levels.contains("off") {
            levels.insert("off", at: 0)
        }
        if let current = currentEffort?.trimmingCharacters(in: .whitespacesAndNewlines), !current.isEmpty, !levels.contains(current) {
            levels.append(current)
        }
        return levels
    }

    static func followDefaultEffortLabel(_ effort: String?) -> String {
        if let title = resolvedEffortDisplay(effort) {
            return String(localized: "Follow default (\(title))")
        }
        return String(localized: "Default [Model Configuration View a44f9f]")
    }

    func modelSummary(_ p: ModelPurpose) -> String {
        let rawModel = p.effective.model.flatMap { $0.isEmpty ? nil : $0 } ?? p.effectiveResolved?.model
        let isOrch = OrchestratorModelLogic.isOrchestratorModelID(rawModel)
        let model = p.effective.model.flatMap { $0.isEmpty ? nil : $0 } ?? Self.resolvedModelDisplay(p.effectiveResolved)
        let effort = isOrch ? nil : (p.effective.effort.flatMap { $0.isEmpty ? nil : $0 } ?? p.effectiveResolved?.effort).flatMap { Self.resolvedEffortDisplay($0) }
        let orchSummary = isOrch ? ModelProfilesLogic.trim(OrchestratorModelLogic.formatSummary(p.effectiveResolved?.orchestrator ?? p.effective.orchestrator)) : nil
        let permission = Self.permissionModeInEffect(p).map { SessionModes.mode($0)?.title ?? SessionModes.listedOption($0).title }
        let result = [model, effort, orchSummary, permission].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
        if !result.isEmpty { return result }
        return p.effective.provider == nil ? String(localized: "Not set up") : String(localized: "Default [Prompt Composer 844b8c]")
    }

    func summary(_ p: ModelPurpose) -> String {
        let provider = p.effective.provider.flatMap { id in providers.first { $0.id == id }?.name ?? id }
        return [provider, p.effective.model, p.effective.effort].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
    }

    var candidates: [ModelProvider] {
        guard let purpose else { return [] }
        return providers.filter { p in
            if p.hidden == true && p.id != draft.provider { return false }
            if let ids = purpose.providerIDs { return ids.contains(p.id) || p.id == draft.provider }
            return p.kind == purpose.kind || p.id == draft.provider
        }
    }

    /// Main Chat's runtimes (How It Runs); empty for every other use and on an older hub.
    var runtimes: [String] {
        guard let purpose, purpose.supports("runtime") else { return [] }
        return purpose.runtimes ?? []
    }

    /// Another provider clears the model, effort and permission; the runtime is not the provider's and stays.
    func chooseProvider(_ id: String) {
        let selected = id.isEmpty ? nil : id
        guard selected != draft.provider else { return }
        draft = ModelBinding(provider: selected, runtime: draft.runtime)
    }

    func restoreInheritance() { draft = ModelBinding() }

    func resetPurposeOverride(_ target: ModelPurpose) async -> Bool {
        guard !loading && !saving && resettingPurposeID == nil else { return false }
        resettingPurposeID = target.id
        defer { resettingPurposeID = nil }
        do {
            guard let api = requestAPI ?? deps.api().map({ owner.client($0) }) else {
                throw APIError(status: 0, message: String(localized: "Not connected to the hub yet"))
            }
            requestAPI = api
            let fields = (target.fields ?? ["provider", "model"]).filter { $0 != "runtime" }
            let patch = ModelConfigurationPatch(
                revision: target.revision,
                binding: ModelBinding(),
                fields: fields,
                candidates: nil,
                includeOrchestrator: target.override.orchestrator != nil
            )
            _ = try await api.saveModelPurpose(target.id, patch: patch)
            error = nil
            conflict = false
            await load()
            await deps.updated()
            return true
        } catch {
            self.error = Self.message(error, singlePurpose: true)
            return false
        }
    }

    /// Returning from a model picker must not reload the server binding over the draft.
    func loadIfNeeded(purposeID: String) async {
        guard loadedPurposeID != purposeID else { return }
        await load(purposeID: purposeID)
    }

    func load(purposeID: String? = nil) async {
        guard !loading && !saving else { return }
        loading = true
        defer { loading = false; loaded = true }
        do {
            guard let api = requestAPI ?? deps.api().map({ owner.client($0) }) else {
                throw APIError(status: 0, message: String(localized: "Not connected to the hub yet"))
            }
            requestAPI = api
            if let purposeID {
                var result = try await api.modelPurpose(purposeID)
                if !result.purpose.hasWritableFields, let category = result.purpose.categoryID, category != result.purpose.id {
                    result = try await api.modelPurpose(category)
                }
                guard result.purpose.kind == "plugin" || (result.purpose.categoryID != nil &&
                    (result.purpose.hasWritableFields || (result.purpose.categoryID == result.purpose.id && result.purpose.uses != nil))) else {
                    purpose = nil
                    throw APIError(status: 0, message: String(localized: "This hub doesn't support model configuration by category yet. Update the server first."))
                }
                accept(result)
                loadedPurposeID = purposeID
            } else {
                let result = try await api.modelConfiguration(view: "inheritance")
                // A hub that lists the background supervisor's use is not asked for it again (#5806); one from before
                // answers for it by its id only, and its row goes after the catalog as before.
                var apart: ModelPurposeDetail?
                if Self.asksApart(result.purposes) { apart = try? await api.modelPurpose(Self.supervise) }
                purposes = Self.listing(result.purposes, apart: apart?.purpose)
                providers = result.providers
                let rev = Self.trim(result.overridesRevision)
                overridesRevision = rev
                switchAllSupported = result.switchAll == true && rev != nil
                if !purposes.isEmpty && categories.isEmpty {
                    error = String(localized: "This hub doesn't support model configuration by category yet. Update the server first.")
                    return
                }
            }
            error = nil
            conflict = false
        } catch {
            self.error = Self.message(error, singlePurpose: purposeID != nil)
        }
    }

    func save() async -> Bool {
        guard !saving && !loading && !conflict && validCandidateChange, let purpose,
              purpose.hasWritableFields || (purpose.fields == nil && (purpose.kind == "plugin" || purpose.uses != nil)) else { return false }
        saving = true
        defer { saving = false }
        do {
            guard let api = requestAPI ?? deps.api().map({ owner.client($0) }) else {
                throw APIError(status: 0, message: String(localized: "Not connected to the hub yet"))
            }
            requestAPI = api
            let normalizedOrch = supportsOrchestrator ? draft.orchestrator?.normalized() : nil
            let binding = ModelBinding(provider: Self.trim(draft.provider), model: Self.trim(draft.model),
                                       effort: supportsOrchestrator ? nil : Self.trim(draft.effort),
                                       runtime: Self.trim(draft.runtime), permissionMode: Self.trim(draft.permissionMode),
                                       orchestrator: normalizedOrch)
            var fields = purpose.fields ?? ["provider", "model"]
            if purpose.isExtensionPurpose {
                let changed = [("provider", draft.provider != purpose.override.provider), ("model", draft.model != purpose.override.model),
                               ("effort", draft.effort != purpose.override.effort), ("runtime", draft.runtime != purpose.override.runtime)]
                fields = fields.filter { field in changed.contains { $0.0 == field && $0.1 } }
            }
            let includeOrchestrator = normalizedOrch != nil || purpose.override.orchestrator != nil
            let patch = ModelConfigurationPatch(revision: purpose.revision, binding: binding, fields: fields,
                                                candidates: candidateChange, includeOrchestrator: includeOrchestrator)
            let result = try await api.saveModelPurpose(purpose.id, patch: patch)
            accept(result)
            error = nil
            conflict = false
            await deps.updated()
            return true
        } catch {
            conflict = (error as? APIError)?.status == 409
            self.error = conflict ? String(localized: "This setting was changed elsewhere. Your edits are still here; reload, then save again.") : Self.message(error, singlePurpose: true)
            return false
        }
    }

    /// The catalog with the use the hub answers for apart (`supervise`) after it: only one that follows a listed
    /// category with fields of its own, and never twice once a hub lists it itself.
    static func listing(_ catalog: [ModelPurpose], apart: ModelPurpose?) -> [ModelPurpose] {
        guard let apart, followsMainChat(apart), let category = apart.categoryID, category != apart.id,
              catalog.contains(where: { $0.id == category }), !catalog.contains(where: { $0.id == apart.id }) else { return catalog }
        return catalog + [apart]
    }

    private static func trim(_ value: String?) -> String? {
        guard let value = value?.trimmingCharacters(in: .whitespacesAndNewlines), !value.isEmpty else { return nil }
        return value
    }

    private static func message(_ error: Error, singlePurpose: Bool = false) -> String {
        if (error as? APIError)?.status == 404 {
            return singlePurpose ? String(localized: "This use no longer exists, or the hub doesn't support unified model configuration yet. Refresh the list of uses or update the server.")
                : String(localized: "This hub doesn't support unified model configuration yet. Update the server first.")
        }
        return error.localizedDescription
    }
}
