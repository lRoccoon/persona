import Foundation
import PersonaWire

// Model selection, execution catalog, and orchestrator wire models split from Models.swift.

/// The launcher / model / effort (and optional 4D runtime/channel route) picked for one of the assistant's conversations,
/// which its next messages run on (#5033, `model_pick` on the session; docs/assistant/model-config.md "A conversation's own
/// model"). Absent: the conversation follows its default rule or keeps what it started with.
/// Stored behind an immutable copy-on-write box so `Session` stays lean on Debug stacks (`MainPagesStackTests`).
nonisolated struct ModelPick: Codable, Hashable, Sendable {
    private final class Storage: Hashable, Sendable {
        let launcher: String
        let model: String?
        let effort: String?
        let runtime: String?
        let channel: String?
        let pinned: Bool?

        init(launcher: String, model: String?, effort: String?, runtime: String?, channel: String?, pinned: Bool?) {
            self.launcher = launcher
            self.model = model
            self.effort = effort
            self.runtime = runtime
            self.channel = channel
            self.pinned = pinned
        }

        static func == (lhs: Storage, rhs: Storage) -> Bool {
            lhs === rhs || (
                lhs.launcher == rhs.launcher &&
                lhs.model == rhs.model &&
                lhs.effort == rhs.effort &&
                lhs.runtime == rhs.runtime &&
                lhs.channel == rhs.channel &&
                lhs.pinned == rhs.pinned
            )
        }

        func hash(into hasher: inout Hasher) {
            hasher.combine(launcher)
            hasher.combine(model)
            hasher.combine(effort)
            hasher.combine(runtime)
            hasher.combine(channel)
            hasher.combine(pinned)
        }
    }

    private var storage: Storage

    var launcher: String {
        get { storage.launcher }
        set { storage = Storage(launcher: newValue, model: model, effort: effort, runtime: runtime, channel: channel, pinned: pinned) }
    }
    var model: String? {
        get { storage.model }
        set { storage = Storage(launcher: launcher, model: newValue, effort: effort, runtime: runtime, channel: channel, pinned: pinned) }
    }
    var effort: String? {
        get { storage.effort }
        set { storage = Storage(launcher: launcher, model: model, effort: newValue, runtime: runtime, channel: channel, pinned: pinned) }
    }
    var runtime: String? {
        get { storage.runtime }
        set { storage = Storage(launcher: launcher, model: model, effort: effort, runtime: newValue, channel: channel, pinned: pinned) }
    }
    var channel: String? {
        get { storage.channel }
        set { storage = Storage(launcher: launcher, model: model, effort: effort, runtime: runtime, channel: newValue, pinned: pinned) }
    }
    /// True when the conversation's own pick is pinned so Switch all models leaves it alone (#31884).
    var pinned: Bool? {
        get { storage.pinned }
        set { storage = Storage(launcher: launcher, model: model, effort: effort, runtime: runtime, channel: channel, pinned: newValue) }
    }

    var isPinned: Bool { pinned == true }

    init(launcher: String, model: String? = nil, effort: String? = nil,
         runtime: String? = nil, channel: String? = nil, pinned: Bool? = nil) {
        storage = Storage(launcher: launcher, model: model, effort: effort, runtime: runtime, channel: channel, pinned: pinned)
    }

    enum CodingKeys: String, CodingKey { case launcher, model, effort, runtime, channel, pinned }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let launcher = try c.decode(String.self, forKey: .launcher)
        let model = try c.decodeIfPresent(String.self, forKey: .model)
        let effort = try c.decodeIfPresent(String.self, forKey: .effort)
        let runtime = try c.decodeIfPresent(String.self, forKey: .runtime)
        let channel = try c.decodeIfPresent(String.self, forKey: .channel)
        let pinned = try c.decodeIfPresent(Bool.self, forKey: .pinned)
        storage = Storage(launcher: launcher, model: model, effort: effort, runtime: runtime, channel: channel, pinned: pinned)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(launcher, forKey: .launcher)
        try c.encodeIfPresent(model, forKey: .model)
        try c.encodeIfPresent(effort, forKey: .effort)
        try c.encodeIfPresent(runtime, forKey: .runtime)
        try c.encodeIfPresent(channel, forKey: .channel)
        try c.encodeIfPresent(pinned, forKey: .pinned)
    }

    /// True when the pick names either a concrete launcher or an explicit execution route dimension.
    var hasSelection: Bool {
        !launcher.isEmpty || !(runtime ?? "").isEmpty || !(channel ?? "").isEmpty
    }
}

/// A model picked while the Agent worked, waiting for its turn to end (`pending_model`, docs/protocol/protocol.md "Queuing
/// a model change", #38346): the model, the effort to run it with, and why it was dropped when switching failed
/// (`error`; a failed pick is only shown). A reference, so `Session` stays lean on Debug stacks (`MainPagesStackTests`).
nonisolated final class QueuedModel: Codable, Hashable, Sendable {
    let model: String
    let effort: String?
    let error: String?

    init(model: String, effort: String? = nil, error: String? = nil) {
        self.model = model
        self.effort = effort.flatMap { $0.isEmpty ? nil : $0 }
        self.error = error.flatMap { $0.isEmpty ? nil : $0 }
    }

    enum CodingKeys: String, CodingKey { case model, effort, error }

    convenience init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let model = try c.decode(String.self, forKey: .model)
        guard !model.isEmpty else { throw DecodingError.dataCorruptedError(forKey: .model, in: c, debugDescription: "empty model") }
        self.init(model: model, effort: try? c.decodeIfPresent(String.self, forKey: .effort), error: try? c.decodeIfPresent(String.self, forKey: .error))
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(model, forKey: .model)
        try c.encodeIfPresent(effort, forKey: .effort)
        try c.encodeIfPresent(error, forKey: .error)
    }

    static func == (lhs: QueuedModel, rhs: QueuedModel) -> Bool {
        lhs === rhs || (lhs.model == rhs.model && lhs.effort == rhs.effort && lhs.error == rhs.error)
    }

    func hash(into hasher: inout Hasher) {
        hasher.combine(model)
        hasher.combine(effort)
        hasher.combine(error)
    }
}

/// Four-dimension execution spec (`server/internal/proto/execspec.go`). Empty dimensions are inherited.
nonisolated struct ExecutionSpec: Codable, Hashable, Sendable {
    var runtime: String? = nil
    var channel: String? = nil
    var model: String? = nil
    var effort: String? = nil
}

/// One runtime declaration from `GET /api/v1/execution/catalog`.
nonisolated struct ExecutionRuntimeCapability: Decodable, Hashable, Sendable {
    var runtime: String
    var protocols: [String]? = nil
    var efforts: [String]? = nil
    var managed: Bool? = nil
}

/// One protocol edge declared on a managed channel model.
nonisolated struct ExecutionChannelEdge: Decodable, Hashable, Sendable {
    var `protocol`: String
    var tier: String
}

/// One model entry offered by a channel in `ExecutionCatalog`.
nonisolated struct ExecutionChannelModel: Decodable, Hashable, Sendable {
    var canonical: String
    var name: String? = nil
    var efforts: [String]? = nil
    var defaultEffort: String? = nil
    var edges: [ExecutionChannelEdge]? = nil

    enum CodingKeys: String, CodingKey {
        case canonical, name, efforts, edges
        case defaultEffort = "default_effort"
    }
}

/// Model-selection policy on a channel (`fixed` vs `passthrough`).
nonisolated struct ExecutionModelPolicy: Decodable, Hashable, Sendable {
    var mode: String
}

/// One channel supply from `GET /api/v1/execution/catalog`.
nonisolated struct ExecutionChannelSupply: Decodable, Hashable, Sendable {
    var name: String
    var displayName: String? = nil
    var kind: String
    var runtime: String? = nil
    var runtimes: [String]? = nil
    var models: [ExecutionChannelModel]? = nil
    var modelPolicy: ExecutionModelPolicy? = nil

    enum CodingKeys: String, CodingKey {
        case name, kind, runtime, runtimes, models
        case displayName = "display_name", modelPolicy = "model_policy"
    }
}

/// Machine readiness entry in `ExecutionCatalog`.
nonisolated struct ExecutionMachineReadiness: Decodable, Hashable, Sendable {
    var machine: String
    var name: String? = nil
    var online: Bool
    var known: Bool
    var runtimes: [String]? = nil
    var channels: [String]? = nil
}

/// Verdict for a `(runtime, channel, model, effort)` combination on a machine.
nonisolated struct ExecutionCombinationVerdict: Decodable, Hashable, Sendable {
    var spec: ExecutionSpec
    var level: String
    var tier: String? = nil
    var recommended: Bool? = nil
}

/// `GET /api/v1/execution/catalog` response (`server/internal/proto/execspec.go`).
nonisolated struct ExecutionCatalog: Decodable, Hashable, Sendable {
    var runtimes: [ExecutionRuntimeCapability]
    var channels: [ExecutionChannelSupply]
    var machines: [ExecutionMachineReadiness]
    var verdicts: [ExecutionCombinationVerdict]? = nil
}

/// Server catalog defaults for an Antigravity Orchestrator model (`orchestrator` on `AgentModel`).
nonisolated struct OrchestratorSpec: Codable, Hashable, Sendable {
    var defaultPlanner: String? = nil
    var defaultExecutor: String? = nil

    enum CodingKeys: String, CodingKey {
        case defaultPlanner = "default_planner"
        case defaultExecutor = "default_executor"
    }
}

/// Selected planner and executor sub-models for an Antigravity Orchestrator model (`orchestrator` wire object).
nonisolated struct OrchestratorConfig: Codable, Hashable, Sendable {
    var planner: String? = nil
    var executor: String? = nil

    enum CodingKeys: String, CodingKey {
        case planner, executor
    }

    init(planner: String? = nil, executor: String? = nil) {
        self.planner = planner
        self.executor = executor
    }

    var isEmpty: Bool { Self.clean(planner) == nil && Self.clean(executor) == nil }

    func normalized() -> OrchestratorConfig? {
        let p = Self.clean(planner)
        let e = Self.clean(executor)
        guard p != nil || e != nil else { return nil }
        return OrchestratorConfig(planner: p, executor: e)
    }

    func encode(to encoder: any Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        if let planner = Self.clean(planner) { try c.encode(planner, forKey: .planner) }
        if let executor = Self.clean(executor) { try c.encode(executor, forKey: .executor) }
    }

    private static func clean(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }
}

/// Local CLI configuration defaults reported for an unmanaged launcher without exposing host paths.
nonisolated struct LocalCLIDefault: Codable, Hashable, Sendable {
    var model: String?
    var modelName: String?
    var effort: String?
    var orchestrator: OrchestratorConfig? = nil
    var originFile: String?
    var settingsTarget: String?
    var warning: String?
    var ignoredModel: String?
    var suggestedModel: String?

    enum CodingKeys: String, CodingKey {
        case model, effort, orchestrator, warning
        case modelName = "model_name"
        case originFile = "origin_file"
        case settingsTarget = "settings_target"
        case ignoredModel = "ignored_model"
        case suggestedModel = "suggested_model"
    }
}

/// One server-supplied thinking effort choice on an `AgentModel`, in display order (weakest first).
/// When picking this effort maps to a distinct concrete model ID, `model` names it; nil means the row's own ID is used.
nonisolated struct ModelEffortOption: Codable, Hashable, Sendable, Identifiable {
    var id: String
    var model: String? = nil

    init(id: String, model: String? = nil) {
        self.id = id
        self.model = model
    }
}

/// What a launcher's agent offers in its own /model menu (`GET /api/v1/machines/{id}/launchers/{name}/models`,
/// docs/assistant/model-config.md「Choosing a model for a new Agent」): Claude Code's aliases and its gateway's models, or Codex's model/list.
nonisolated struct LauncherModels: Codable, Hashable, Sendable {
    /// What the launcher runs: claude, codex, traex, a runtime's.
    var agent: String
    /// Empty: its agent has no list to ask for.
    var models: [AgentModel]
    /// Why a picked model would not reach the agent (the launcher passes its own --model); nil: it would.
    var locked: String?
    /// Model Settings' list (#943): the machine whose CLI answered.
    var machine: String? = nil

    /// The node confirms this launcher and host can honor a model for this start. Absent on older nodes.
    var supportsStartModel: Bool? = nil
    var localDefault: LocalCLIDefault? = nil
    /// How the launcher's channel treats a model it does not list (#26266): "fixed" takes only its own, "passthrough"
    /// any ID. Absent (or empty) from an older hub: `isFixedModelPolicy` then decides from `locked` and the agent.
    var modelPolicy: String? = nil
    /// Server-declared effort rule ("any", "listed", or "none"). Optional; nil falls back to legacy client rules.
    var effortRule: String? = nil

    enum CodingKeys: String, CodingKey {
        case agent, models, locked, machine
        case supportsStartModel = "supports_start_model"
        case localDefault = "local_default"
        case modelPolicy = "model_policy"
        case effortRule = "effort_rule"
    }

    /// The agent takes a model ID typed by hand (#1644): Claude Code's `--model` / `/model` and Codex's `--model` take any
    /// string, and so does a work agent started in herdr (`pi`, the Cursor CLI, the Antigravity CLI: `workagent.go`).
    /// New Agent separately supports a typed ID for a native Oh My Pi start.
    static func takesTypedModel(agent: String) -> Bool {
        agent == "claude" || agent == "codex" || agent == "pi" || agent == "cursor" || agent == "agy"
    }

    /// The shared model settings can take a typed ID and the launcher does not pass its own --model.
    var takesTypedModel: Bool { locked == nil && Self.takesTypedModel(agent: agent) }

    /// Only the listed models can be picked (the web's `isFixedModelPolicy`): the launcher passes its own model, the
    /// channel says it is fixed, or an older hub says nothing and the agent takes no typed ID.
    var isFixedModelPolicy: Bool {
        locked?.isEmpty == false || modelPolicy == "fixed"
            || ((modelPolicy ?? "").isEmpty && !Self.takesTypedModel(agent: agent))
    }
}

nonisolated struct AgentModel: Codable, Hashable, Sendable, Identifiable {
    /// What a start sends as `model` (Claude's aliases too: opus, sonnet…).
    var id: String
    var name: String
    var description: String?
    /// The model an alias stands for with this launcher's settings (opus → its model id).
    var resolved: String?
    /// What the agent runs when no model is given: picking it is picking none.
    var isDefault: Bool = false
    /// The thinking efforts it takes, weakest first; nil or empty: none.
    var efforts: [String]?
    var defaultEffort: String?
    /// Server-supplied ordered thinking effort choices, each optionally naming the concrete target model ID.
    /// When present, clients render these verbatim without deriving per-agent effort rules.
    var effortOptions: [ModelEffortOption]? = nil
    /// An ID the user typed before that ran, remembered on the hub for this computer and launcher (#1644); listed after
    /// the agent's own, most recent first, with no efforts (not known). It can be forgotten.
    var custom = false
    /// Other spellings the hub folded into this row because they run the same model and context window (#10365).
    /// Absent from an older hub, which lists every spelling as its own row.
    var aliases: [String]?
    /// Map of effort level -> effort-suffixed model ID for launchers like Antigravity.
    var effortModels: [String: String]? = nil
    /// Default planner/executor role models reported for Antigravity Orchestrator catalog entries.
    var orchestrator: OrchestratorSpec? = nil
    /// The model's native context window in tokens, as the upstream catalog row says it. 0 or nil: unknown
    /// (older runtimes and some gateways leave this out; Claude Code defaults to 200K when unknown).
    var contextWindow: Int? = nil

    enum CodingKeys: String, CodingKey {
        case id, name, description, resolved, efforts, custom, aliases, orchestrator
        case isDefault = "default", defaultEffort = "default_effort", effortOptions = "effort_options", effortModels = "effort_models"
        case contextWindow = "context_window"
    }

    init(id: String, name: String, description: String? = nil, resolved: String? = nil, isDefault: Bool = false,
         efforts: [String]? = nil, defaultEffort: String? = nil, custom: Bool = false, aliases: [String]? = nil,
         effortModels: [String: String]? = nil, orchestrator: OrchestratorSpec? = nil,
         effortOptions: [ModelEffortOption]? = nil, contextWindow: Int? = nil) {
        self.id = id
        self.name = name
        self.description = description
        self.resolved = resolved
        self.isDefault = isDefault
        self.efforts = efforts
        self.defaultEffort = defaultEffort
        self.effortOptions = effortOptions
        self.custom = custom
        self.aliases = aliases
        self.effortModels = effortModels
        self.orchestrator = orchestrator
        self.contextWindow = contextWindow
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? id
        description = try c.decodeIfPresent(String.self, forKey: .description)
        resolved = try c.decodeIfPresent(String.self, forKey: .resolved)
        isDefault = try c.decodeIfPresent(Bool.self, forKey: .isDefault) ?? false
        efforts = try c.decodeIfPresent([String].self, forKey: .efforts)
        defaultEffort = try c.decodeIfPresent(String.self, forKey: .defaultEffort)
        effortOptions = try c.decodeIfPresent([ModelEffortOption].self, forKey: .effortOptions)
        custom = try c.decodeIfPresent(Bool.self, forKey: .custom) ?? false
        aliases = try c.decodeIfPresent([String].self, forKey: .aliases)
        effortModels = try c.decodeIfPresent([String: String].self, forKey: .effortModels)
        orchestrator = try c.decodeIfPresent(OrchestratorSpec.self, forKey: .orchestrator)
        contextWindow = c.decodeLossyIfPresent(Int.self, forKey: .contextWindow)
    }

    /// Selectable effort IDs: server-supplied `effortOptions` verbatim when present, else `efforts`.
    var selectableEfforts: [String]? {
        if let effortOptions { return effortOptions.map(\.id) }
        return efforts
    }

    /// Concrete model ID run when `effort` is selected on this row, falling back to `effortModels` or `id`.
    func modelID(forEffort effort: String) -> String {
        if let opt = effortOptions?.first(where: { $0.id == effort }) {
            return opt.model ?? id
        }
        return effortModels?[effort] ?? id
    }
}
