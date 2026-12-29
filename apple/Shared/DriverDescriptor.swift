import Foundation
import PersonaWire

// Client wire projection and resolver for `proto.DriverDescriptorWire`
// (`server/internal/proto/driver.go`, `server/internal/agentexec/builtin/descriptors.go`).
//
// Compatibility (docs/protocol/rolling-upgrade-compatibility.md):
// - Every wire field is optional and additive; older hubs omit `Launcher.driver`.
// - Unknown JSON keys are ignored and malformed optional fields never fail decoding.
// - Every closed vocabulary enum decodes unrecognized newer-peer values to `.unknown(String)`
//   rather than coercing them to a known case.
// - Resolution prefers an explicit wire descriptor first, then falls back to the built-in
//   descriptor table (with alias folding) and legacy static predicates/brand tables.

// MARK: - Closed wire vocabularies

nonisolated enum DriverFamily: UnknownFallbackCodableEnum {
    case claude
    case codex
    case agy
    case traex
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "claude": self = .claude
        case "codex": self = .codex
        case "agy": self = .agy
        case "traex": self = .traex
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .claude: "claude"
        case .codex: "codex"
        case .agy: "agy"
        case .traex: "traex"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverProtocol: UnknownFallbackCodableEnum {
    case cli
    case appServer
    case acp
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "cli": self = .cli
        case "app-server": self = .appServer
        case "acp": self = .acp
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .cli: "cli"
        case .appServer: "app-server"
        case .acp: "acp"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverPermissionMode: UnknownFallbackCodableEnum {
    case `default`
    case acceptEdits
    case plan
    case auto
    case bypassPermissions
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "default": self = .default
        case "acceptEdits": self = .acceptEdits
        case "plan": self = .plan
        case "auto": self = .auto
        case "bypassPermissions": self = .bypassPermissions
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .default: "default"
        case .acceptEdits: "acceptEdits"
        case .plan: "plan"
        case .auto: "auto"
        case .bypassPermissions: "bypassPermissions"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverEffortLevel: UnknownFallbackCodableEnum {
    case minimal
    case low
    case medium
    case high
    case xhigh
    case max
    case ultra
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "minimal": self = .minimal
        case "low": self = .low
        case "medium": self = .medium
        case "high": self = .high
        case "xhigh": self = .xhigh
        case "max": self = .max
        case "ultra": self = .ultra
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .minimal: "minimal"
        case .low: "low"
        case .medium: "medium"
        case .high: "high"
        case .xhigh: "xhigh"
        case .max: "max"
        case .ultra: "ultra"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverIconKind: UnknownFallbackCodableEnum {
    case builtin
    case `extension`
    case url
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "builtin": self = .builtin
        case "extension": self = .extension
        case "url": self = .url
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .builtin: "builtin"
        case .extension: "extension"
        case .url: "url"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverTakeoverKind: UnknownFallbackCodableEnum {
    case claude
    case codex
    case driver
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "claude": self = .claude
        case "codex": self = .codex
        case "driver": self = .driver
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .claude: "claude"
        case .codex: "codex"
        case .driver: "driver"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverAttestation: UnknownFallbackCodableEnum {
    case none
    case pidLineage
    case verifiedCompanion
    case sandboxRelay
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "none": self = .none
        case "pid-lineage": self = .pidLineage
        case "verified-companion": self = .verifiedCompanion
        case "sandbox-relay": self = .sandboxRelay
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .none: "none"
        case .pidLineage: "pid-lineage"
        case .verifiedCompanion: "verified-companion"
        case .sandboxRelay: "sandbox-relay"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverPackageKind: UnknownFallbackCodableEnum {
    case builtin
    case `extension`
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "builtin": self = .builtin
        case "extension": self = .extension
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .builtin: "builtin"
        case .extension: "extension"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverEffortVia: UnknownFallbackCodableEnum {
    case cliFlag
    case env
    case acpConfig
    case modelSuffix
    case none
    case param
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "cli_flag": self = .cliFlag
        case "env": self = .env
        case "acp_config": self = .acpConfig
        case "model_suffix": self = .modelSuffix
        case "none": self = .none
        case "param": self = .param
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .cliFlag: "cli_flag"
        case .env: "env"
        case .acpConfig: "acp_config"
        case .modelSuffix: "model_suffix"
        case .none: "none"
        case .param: "param"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverWireProtocol: UnknownFallbackCodableEnum {
    case anthropicMessages
    case openaiResponses
    case openaiChat
    case geminiNative
    case acpNative
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "anthropic_messages": self = .anthropicMessages
        case "openai_responses": self = .openaiResponses
        case "openai_chat": self = .openaiChat
        case "gemini_native": self = .geminiNative
        case "acp_native": self = .acpNative
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .anthropicMessages: "anthropic_messages"
        case .openaiResponses: "openai_responses"
        case .openaiChat: "openai_chat"
        case .geminiNative: "gemini_native"
        case .acpNative: "acp_native"
        case .unknown(let raw): raw
        }
    }
}

nonisolated enum DriverTranscriptKind: UnknownFallbackCodableEnum {
    case claudeJSONL
    case codexRollout
    case codexSQLite
    case agyJSON
    case runtimeItems
    case none
    case unknown(String)

    init?(knownWireValue: String) {
        switch knownWireValue {
        case "claude-jsonl": self = .claudeJSONL
        case "codex-rollout": self = .codexRollout
        case "codex-sqlite": self = .codexSQLite
        case "agy-json": self = .agyJSON
        case "runtime-items": self = .runtimeItems
        case "none": self = .none
        default: return nil
        }
    }

    static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

    var rawValue: String {
        switch self {
        case .claudeJSONL: "claude-jsonl"
        case .codexRollout: "codex-rollout"
        case .codexSQLite: "codex-sqlite"
        case .agyJSON: "agy-json"
        case .runtimeItems: "runtime-items"
        case .none: "none"
        case .unknown(let raw): raw
        }
    }
}

// MARK: - Wire structs (`proto.DriverDescriptorWire`)
// Nested under a `nonisolated enum` so property wrappers inside synthesized-Codable structs stay
// nonisolated under `-default-isolation MainActor` without tripping Swift's mutable-property check.
nonisolated enum DriverWireScope {
    struct DriverIconWire: Codable, Hashable, Sendable {
        @LossyOptional var kind: DriverIconKind? = nil
        @LossyOptional var key: String? = nil
        @LossyOptional var path: String? = nil

        enum CodingKeys: String, CodingKey { case kind, key, path }
    }

    struct DriverBrandWire: Codable, Hashable, Sendable {
        @LossyOptional var accent: String? = nil
        @LossyOptional var glyph: String? = nil

        enum CodingKeys: String, CodingKey { case accent, glyph }
    }

    struct DriverUsesWire: Codable, Hashable, Sendable {
        @DefaultFalse var interactiveSession: Bool = false
        @DefaultFalse var hostedAssistant: Bool = false
        @DefaultFalse var modelInvocation: Bool = false
        @DefaultFalse var modelDiscovery: Bool = false
        @DefaultFalse var healthProbe: Bool = false
        @DefaultFalse var terminalPane: Bool = false
        @DefaultFalse var resumeSession: Bool = false

        enum CodingKeys: String, CodingKey {
            case interactiveSession = "interactive_session"
            case hostedAssistant = "hosted_assistant"
            case modelInvocation = "model_invocation"
            case modelDiscovery = "model_discovery"
            case healthProbe = "health_probe"
            case terminalPane = "terminal_pane"
            case resumeSession = "resume_session"
        }
    }

    struct DriverDispatchWire: Codable, Hashable, Sendable {
        @DefaultFalse var nativeInbox: Bool = false
        @DefaultFalse var nativeReview: Bool = false
        @DefaultFalse var companion: Bool = false
        @DefaultFalse var headless: Bool = false
        @DefaultFalse var needsAssistantBackend: Bool = false
        @DefaultFalse var chatModes: Bool = false

        enum CodingKeys: String, CodingKey {
            case nativeInbox = "native_inbox"
            case nativeReview = "native_review"
            case companion
            case headless
            case needsAssistantBackend = "needs_assistant_backend"
            case chatModes = "chat_modes"
        }
    }

    struct DriverRuntimeWire: Codable, Hashable, Sendable {
        @LossyOptional var wireProtocols: [DriverWireProtocol]? = nil
        @LossyOptional var effortVia: DriverEffortVia? = nil
        @LossyOptional var liveSwitch: [String]? = nil
        @DefaultFalse var resumeAcrossChannel: Bool = false
        @LossyOptional var modelFamilies: [String]? = nil
        @DefaultFalse var managed: Bool = false

        enum CodingKeys: String, CodingKey {
            case wireProtocols = "wire_protocols"
            case effortVia = "effort_via"
            case liveSwitch = "live_switch"
            case resumeAcrossChannel = "resume_across_channel"
            case modelFamilies = "model_families"
            case managed
        }
    }

    struct DriverBehaviorsWire: Codable, Hashable, Sendable {
        @DefaultFalse var firstMessageDirectStart: Bool = false
        @DefaultFalse var rewind: Bool = false
        @DefaultFalse var fork: Bool = false
        @DefaultFalse var runHere: Bool = false
        @DefaultFalse var terminalClaim: Bool = false
        @LossyOptional var transcriptKinds: [DriverTranscriptKind]? = nil
        @DefaultFalse var history: Bool = false
        @DefaultFalse var checkpoint: Bool = false
        @DefaultFalse var assistant: Bool = false
        @DefaultFalse var modelRun: Bool = false
        @DefaultFalse var modelCatalog: Bool = false
        @DefaultFalse var usageReader: Bool = false
        @DefaultFalse var hookInstall: Bool = false

        enum CodingKeys: String, CodingKey {
            case firstMessageDirectStart = "first_message_direct_start"
            case rewind
            case fork
            case runHere = "run_here"
            case terminalClaim = "terminal_claim"
            case transcriptKinds = "transcript_kinds"
            case history
            case checkpoint
            case assistant
            case modelRun = "model_run"
            case modelCatalog = "model_catalog"
            case usageReader = "usage_reader"
            case hookInstall = "hook_install"
        }
    }

    struct DriverTakeoverWire: Codable, Hashable, Sendable {
        @DefaultFalse var supported: Bool = false
        @LossyOptional var kind: DriverTakeoverKind? = nil

        enum CodingKeys: String, CodingKey { case supported, kind }
    }

    struct DriverOriginWire: Codable, Hashable, Sendable {
        @DefaultFalse var inboxPolicy: Bool = false
        @LossyOptional var attestation: DriverAttestation? = nil

        enum CodingKeys: String, CodingKey {
            case inboxPolicy = "inbox_policy"
            case attestation
        }
    }

    struct DriverPackageWire: Codable, Hashable, Sendable {
        @LossyOptional var kind: DriverPackageKind? = nil
        @LossyOptional var name: String? = nil
        @LossyOptional var version: String? = nil
        @LossyOptional var path: String? = nil

        enum CodingKeys: String, CodingKey { case kind, name, version, path }
    }

    /// Wire projection of `proto.DriverDescriptorWire` carried on `Launcher.driver`.
    struct DriverDescriptorWire: Codable, Hashable, Sendable {
        @LossyOptional var version: Int? = nil
        @LossyOptional var family: DriverFamily? = nil
        @LossyOptional var `protocol`: DriverProtocol? = nil
        @LossyOptional var extID: String? = nil
        @LossyOptional var runtimeID: String? = nil

        @LossyOptional var displayName: String? = nil
        @LossyOptional var aliases: [String]? = nil
        @LossyOptional var icon: DriverIconWire? = nil
        @LossyOptional var brand: DriverBrandWire? = nil
        @LossyOptional var searchTerms: [String]? = nil

        @LossyOptional var permissionModes: [DriverPermissionMode]? = nil
        @LossyOptional var refusesStartPermissionModes: Bool? = nil
        @LossyOptional var chatPermissionModes: [DriverPermissionMode]? = nil
        @LossyOptional var inboxPermissionModes: [DriverPermissionMode]? = nil
        @LossyOptional var effortLevels: [DriverEffortLevel]? = nil
        @LossyOptional var defaultEffort: DriverEffortLevel? = nil
        @LossyOptional var allowAutoEffort: Bool? = nil
        @LossyOptional var modeMapping: DriverModeMappingWire? = nil

        @LossyOptional var uses: DriverUsesWire? = nil
        @LossyOptional var dispatch: DriverDispatchWire? = nil
        @LossyOptional var runtime: DriverRuntimeWire? = nil
        @LossyOptional var behaviors: DriverBehaviorsWire? = nil

        @LossyOptional var takeover: DriverTakeoverWire? = nil
        @LossyOptional var originAttestation: DriverOriginWire? = nil
        @LossyOptional var guestIsolation: Bool? = nil
        @LossyOptional var package: DriverPackageWire? = nil

        enum CodingKeys: String, CodingKey {
            case version, family, `protocol`, aliases, icon, brand, uses, dispatch, runtime, behaviors, takeover, package
            case extID = "ext_id"
            case runtimeID = "runtime_id"
            case displayName = "display_name"
            case searchTerms = "search_terms"
            case permissionModes = "permission_modes"
            case refusesStartPermissionModes = "refuses_start_permission_modes"
            case chatPermissionModes = "chat_permission_modes"
            case inboxPermissionModes = "inbox_permission_modes"
            case effortLevels = "effort_levels"
            case defaultEffort = "default_effort"
            case allowAutoEffort = "allow_auto_effort"
            case modeMapping = "mode_mapping"
            case originAttestation = "origin_attestation"
            case guestIsolation = "guest_isolation"
        }

        /// Trimmed non-empty `displayName`, if present.
        var effectiveDisplayName: String? {
            NonEmptyString.normalize(displayName)
        }

        /// Known start permission modes in wire order, with unrecognized newer-peer tokens filtered out.
        var knownPermissionModes: [DriverPermissionMode]? {
            permissionModes.map { Self.uniqueKnown($0, isKnown: \.isKnown) }
        }

        /// Known effort levels in wire order, with unrecognized newer-peer tokens filtered out.
        var knownEffortLevels: [DriverEffortLevel]? {
            effortLevels.map { Self.uniqueKnown($0, isKnown: \.isKnown) }
        }

        /// Reports whether `candidate` matches this descriptor's canonical family or any declared alias
        /// after case and separator folding.
        func matchesIdentity(_ candidate: String?) -> Bool {
            let want = DriverDescriptorBuiltins.normalizeID(candidate)
            guard !want.isEmpty else { return false }
            if let family, !family.rawValue.isEmpty,
               DriverDescriptorBuiltins.normalizeID(family.rawValue) == want {
                return true
            }
            if let aliases, aliases.contains(where: { DriverDescriptorBuiltins.normalizeID($0) == want }) {
                return true
            }
            return false
        }

        private static func uniqueKnown<T: Hashable>(_ values: [T], isKnown: (T) -> Bool) -> [T] {
            var seen = Set<T>()
            return values.filter { isKnown($0) && seen.insert($0).inserted }
        }
    }
}

typealias DriverIconWire = DriverWireScope.DriverIconWire
typealias DriverBrandWire = DriverWireScope.DriverBrandWire
typealias DriverUsesWire = DriverWireScope.DriverUsesWire
typealias DriverDispatchWire = DriverWireScope.DriverDispatchWire
typealias DriverRuntimeWire = DriverWireScope.DriverRuntimeWire
typealias DriverBehaviorsWire = DriverWireScope.DriverBehaviorsWire
typealias DriverTakeoverWire = DriverWireScope.DriverTakeoverWire
typealias DriverOriginWire = DriverWireScope.DriverOriginWire
typealias DriverPackageWire = DriverWireScope.DriverPackageWire
typealias DriverDescriptorWire = DriverWireScope.DriverDescriptorWire

nonisolated struct DriverModeMappingWire: Codable, Hashable, Sendable {
    var permission: [DriverPermissionMode: String]? = nil
    var effort: [DriverEffortLevel: String]? = nil

    enum CodingKeys: String, CodingKey { case permission, effort }

    init(permission: [DriverPermissionMode: String]? = nil, effort: [DriverEffortLevel: String]? = nil) {
        self.permission = permission
        self.effort = effort
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        if let rawPermission = c.decodeLossyIfPresent([String: String].self, forKey: .permission) {
            var mapped: [DriverPermissionMode: String] = [:]
            mapped.reserveCapacity(rawPermission.count)
            for (k, v) in rawPermission {
                mapped[DriverPermissionMode(wireValue: k)] = v
            }
            permission = mapped
        }
        if let rawEffort = c.decodeLossyIfPresent([String: String].self, forKey: .effort) {
            var mapped: [DriverEffortLevel: String] = [:]
            mapped.reserveCapacity(rawEffort.count)
            for (k, v) in rawEffort {
                mapped[DriverEffortLevel(wireValue: k)] = v
            }
            effort = mapped
        }
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        if let permission {
            var raw: [String: String] = [:]
            raw.reserveCapacity(permission.count)
            for (k, v) in permission {
                raw[k.rawValue] = v
            }
            try c.encode(raw, forKey: .permission)
        }
        if let effort {
            var raw: [String: String] = [:]
            raw.reserveCapacity(effort.count)
            for (k, v) in effort {
                raw[k.rawValue] = v
            }
            try c.encode(raw, forKey: .effort)
        }
    }
}

// MARK: - Unified per-session takeover capability (w7-f5)

/// Unified per-session takeover affordance combining the driver's takeover mechanism (`DriverTakeoverKind`)
/// with the session's live takeover state (`running`, `canResume`, `reason`).
nonisolated struct TakeoverCapability: Equatable, Hashable, Sendable {
    var kind: DriverTakeoverKind
    var running: Bool
    var canResume: Bool
    var reason: String? = nil
    var appOwned: Bool = false

    /// Whether this Apple client build implements an executable takeover route for `kind`.
    var isExecutable: Bool {
        kind == .codex || kind == .claude
    }

    /// Whether "Continue in a new session" is offered alongside takeover.
    var supportsContinuation: Bool {
        kind == .codex
    }
}

// MARK: - Built-in descriptor table (aligned with `server/internal/agentexec/builtin/descriptors.go`)

nonisolated enum DriverDescriptorBuiltins {
    static let version = 1

    private static let allPermissionModes: [DriverPermissionMode] = [
        .default, .acceptEdits, .plan, .auto, .bypassPermissions,
    ]

    private static let agentInboxPermissionModes: [DriverPermissionMode] = [
        .default, .acceptEdits, .auto, .bypassPermissions,
    ]

    private static let claudeEffortLevels: [DriverEffortLevel] = [
        .low, .medium, .high, .xhigh, .max,
    ]

    private static let codexEffortLevels: [DriverEffortLevel] = [
        .minimal, .low, .medium, .high, .xhigh, .max, .ultra,
    ]

    static let claude = DriverDescriptorWire(
        version: version,
        family: .claude,
        protocol: .cli,
        displayName: "Claude Code",
        aliases: ["claude-code", "claudecode"],
        icon: DriverIconWire(kind: .builtin, key: "claude"),
        permissionModes: allPermissionModes,
        refusesStartPermissionModes: false,
        inboxPermissionModes: agentInboxPermissionModes,
        effortLevels: claudeEffortLevels,
        allowAutoEffort: true,
        uses: DriverUsesWire(
            interactiveSession: true,
            hostedAssistant: true,
            modelInvocation: true,
            modelDiscovery: true,
            healthProbe: true,
            terminalPane: true,
            resumeSession: true
        ),
        dispatch: DriverDispatchWire(
            nativeInbox: true,
            nativeReview: true,
            headless: true
        ),
        runtime: DriverRuntimeWire(
            wireProtocols: [.anthropicMessages],
            effortVia: .cliFlag,
            liveSwitch: ["model", "effort"],
            resumeAcrossChannel: true,
            modelFamilies: ["claude"],
            managed: true
        ),
        behaviors: DriverBehaviorsWire(
            runHere: true,
            transcriptKinds: [.claudeJSONL],
            history: true,
            assistant: true,
            modelRun: true,
            modelCatalog: true
        ),
        takeover: DriverTakeoverWire(supported: true, kind: .claude)
    )

    static let codex = DriverDescriptorWire(
        version: version,
        family: .codex,
        protocol: .appServer,
        displayName: "Codex",
        aliases: ["codex-cli", "codexcli"],
        icon: DriverIconWire(kind: .builtin, key: "codex"),
        permissionModes: allPermissionModes,
        refusesStartPermissionModes: false,
        inboxPermissionModes: agentInboxPermissionModes,
        effortLevels: codexEffortLevels,
        allowAutoEffort: true,
        uses: DriverUsesWire(
            interactiveSession: true,
            hostedAssistant: true,
            modelInvocation: true,
            modelDiscovery: true,
            healthProbe: true,
            terminalPane: true,
            resumeSession: true
        ),
        dispatch: DriverDispatchWire(
            nativeInbox: true,
            nativeReview: true,
            headless: true
        ),
        runtime: DriverRuntimeWire(
            wireProtocols: [.openaiResponses],
            effortVia: .cliFlag,
            liveSwitch: ["model", "effort"],
            resumeAcrossChannel: true,
            modelFamilies: ["gpt"],
            managed: true
        ),
        behaviors: DriverBehaviorsWire(
            firstMessageDirectStart: true,
            runHere: true,
            transcriptKinds: [.codexRollout, .codexSQLite],
            history: true,
            assistant: true,
            modelRun: true,
            modelCatalog: true
        ),
        takeover: DriverTakeoverWire(supported: true, kind: .codex)
    )

    static let agy = DriverDescriptorWire(
        version: version,
        family: .agy,
        protocol: .acp,
        displayName: "Antigravity",
        aliases: ["antigravity"],
        icon: DriverIconWire(kind: .builtin, key: "agy"),
        permissionModes: allPermissionModes,
        refusesStartPermissionModes: false,
        inboxPermissionModes: [.default, .acceptEdits, .bypassPermissions],
        effortLevels: claudeEffortLevels,
        allowAutoEffort: false,
        uses: DriverUsesWire(
            interactiveSession: true,
            hostedAssistant: true,
            modelInvocation: true,
            modelDiscovery: true,
            healthProbe: true,
            terminalPane: true,
            resumeSession: true
        ),
        dispatch: DriverDispatchWire(
            companion: true,
            headless: true,
            needsAssistantBackend: true
        ),
        runtime: DriverRuntimeWire(
            wireProtocols: [.geminiNative],
            effortVia: .acpConfig,
            liveSwitch: ["model"],
            resumeAcrossChannel: true,
            modelFamilies: ["gemini"],
            managed: true
        ),
        behaviors: DriverBehaviorsWire(
            transcriptKinds: [.agyJSON],
            history: true,
            assistant: true,
            modelRun: true,
            modelCatalog: true
        )
    )

    static let traex = DriverDescriptorWire(
        version: version,
        family: .traex,
        protocol: .cli,
        displayName: "TRAE CLI",
        aliases: ["traecli", "trae-cli", "trae_cli"],
        icon: DriverIconWire(kind: .builtin, key: "traex"),
        permissionModes: nil,
        refusesStartPermissionModes: true,
        chatPermissionModes: allPermissionModes,
        inboxPermissionModes: agentInboxPermissionModes,
        effortLevels: codexEffortLevels,
        allowAutoEffort: false,
        uses: DriverUsesWire(
            interactiveSession: true,
            hostedAssistant: true,
            modelInvocation: false,
            modelDiscovery: true,
            healthProbe: true,
            terminalPane: true,
            resumeSession: true
        ),
        dispatch: DriverDispatchWire(
            nativeInbox: true,
            chatModes: true
        ),
        behaviors: DriverBehaviorsWire(
            transcriptKinds: [.codexRollout],
            history: true,
            assistant: true,
            modelRun: false,
            modelCatalog: true
        )
    )

    static let all: [DriverDescriptorWire] = [claude, codex, agy, traex]

    /// Folds case and separators (`_`, `-`, `.`, whitespace), matching `agentexec.normalizeFamilyID`.
    static func normalizeID(_ raw: String?) -> String {
        guard let raw else { return "" }
        return raw.trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased()
            .filter { !($0.isWhitespace || $0 == "_" || $0 == "-" || $0 == ".") }
    }

    /// Looks up a built-in descriptor by canonical family.
    static func descriptor(forFamily family: DriverFamily) -> DriverDescriptorWire? {
        switch family {
        case .claude: claude
        case .codex: codex
        case .agy: agy
        case .traex: traex
        case .unknown: nil
        }
    }

    /// Resolves a canonical family ID or alias to its canonical family using case/separator folding, without
    /// materializing a descriptor (keeps hot view predicates stack-light).
    static func family(matching raw: String?) -> DriverFamily? {
        switch normalizeID(raw) {
        case "claude", "claudecode": .claude
        case "codex", "codexcli": .codex
        case "agy", "antigravity": .agy
        case "traex", "traecli": .traex
        default: nil
        }
    }

    /// Resolves a canonical family ID or alias to its built-in descriptor using case/separator folding.
    static func descriptor(matching raw: String?) -> DriverDescriptorWire? {
        guard let family = family(matching: raw) else { return nil }
        return descriptor(forFamily: family)
    }

    /// Built-in display name for a family, keeping hot view paths from building a full `ResolvedDriver`.
    static func displayName(for family: DriverFamily) -> String? {
        switch family {
        case .claude: claude.effectiveDisplayName
        case .codex: codex.effectiveDisplayName
        case .agy: agy.effectiveDisplayName
        case .traex: traex.effectiveDisplayName
        case .unknown: nil
        }
    }

    /// Built-in brand asset for a family.
    static func brandAsset(for family: DriverFamily) -> String? {
        switch family {
        case .claude: Theme.Brand.claude
        case .codex: Theme.Brand.openAI
        case .agy: Theme.Brand.agy
        case .traex: Theme.Brand.trae
        case .unknown: nil
        }
    }

    /// Built-in takeover declaration for a family.
    static func takeoverWire(for family: DriverFamily) -> DriverTakeoverWire? {
        switch family {
        case .claude: claude.takeover
        case .codex: codex.takeover
        case .agy, .traex, .unknown: nil
        }
    }

    /// Built-in rewind behavior for a family.
    static func behaviorsRewind(for family: DriverFamily) -> Bool {
        switch family {
        case .claude: claude.behaviors?.rewind ?? false
        case .codex: codex.behaviors?.rewind ?? false
        case .agy: agy.behaviors?.rewind ?? false
        case .traex: traex.behaviors?.rewind ?? false
        case .unknown: false
        }
    }

    /// Maps a built-in icon key or folded product alias to its bundled `Theme.Brand` asset name.
    /// Returns `nil` for unknown keys so callers render a letter-tile fallback.
    static func brandAsset(forIconKey key: String?) -> String? {
        guard let key else { return nil }
        let product = key.split(separator: "·", maxSplits: 1).first.map(String.init) ?? key
        switch normalizeID(product) {
        case "claude", "claudecode": return Theme.Brand.claude
        case "codex", "codexcli", "openai": return Theme.Brand.openAI
        case "trae", "traecli", "traeagent", "traex": return Theme.Brand.trae
        case "opencode": return Theme.Brand.opencode
        case "pi", "piweb": return Theme.Brand.pi
        case "gemini", "geminicli": return Theme.Brand.gemini
        case "cursor", "cursoragent": return Theme.Brand.cursor
        case "grok", "grokbuild", "grokchat", "grokcli": return Theme.Brand.grok
        case "agy", "antigravity", "antigravitycli", "antigravitydesktop", "googleantigravity": return Theme.Brand.agy
        case "dsh", "deepseekharness": return Theme.Brand.dsh
        case "kimi", "kimicli": return Theme.Brand.kimi
        case "copilot", "copilotcli", "githubcopilot", "githubcopilotcli": return Theme.Brand.copilot
        default: return nil
        }
    }

    /// Resolves a `DriverIconWire` to a bundled `Theme.Brand` asset when it names a known built-in key.
    static func brandAsset(for icon: DriverIconWire?) -> String? {
        guard let icon else { return nil }
        switch icon.kind {
        case .builtin?, nil:
            return brandAsset(forIconKey: icon.key)
        case .extension?, .url?, .unknown?:
            return nil
        }
    }
}

// MARK: - ResolvedDriver & descriptor-first resolver

/// Effective driver facts resolved with descriptor priority and built-in/legacy fallback.
nonisolated struct ResolvedDriver: Equatable, Hashable, Sendable {
    var family: DriverFamily
    var wireDescriptor: DriverDescriptorWire?
    var effectiveDescriptor: DriverDescriptorWire?
    var displayName: String?
    var icon: DriverIconWire?
    var brand: DriverBrandWire?
    var brandAsset: String?
    var permissionModes: [DriverPermissionMode]?
    var refusesStartPermissionModes: Bool
    var effortLevels: [DriverEffortLevel]?
    var allowAutoEffort: Bool
    var uses: DriverUsesWire?
    var dispatch: DriverDispatchWire?
    var runtime: DriverRuntimeWire?
    var behaviors: DriverBehaviorsWire?
    var takeover: DriverTakeoverWire?

    var isClaude: Bool { family == .claude }
    var isCodex: Bool { family == .codex }
    var isAgy: Bool { family == .agy }
    var isTraex: Bool { family == .traex }
    var isKnownFamily: Bool { family.isKnown }

    /// CLI resume command verb for terminal sessions.
    var resumeCommand: String {
        switch family {
        case .codex: "codex resume"
        case .traex: "traex resume"
        case .claude, .agy, .unknown: "claude --resume"
        }
    }
}

/// Resolves only the driver family with descriptor priority (`descriptor` first) and built-in/static fallback.
/// View predicates use this instead of building a full `ResolvedDriver`.
nonisolated func resolveDriverFamily(
    descriptor: DriverDescriptorWire? = nil,
    agent: String? = nil,
    sourceKind: String? = nil,
    defaultToClaudeWhenEmpty: Bool = false
) -> DriverFamily {
    if let wireFamily = descriptor?.family, wireFamily.isKnown || !wireFamily.rawValue.isEmpty {
        return wireFamily
    }
    if sourceKind == "codex_app_server" || sourceKind == "codex_history" {
        return .codex
    }
    if let trimmed = agent?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty {
        return DriverDescriptorBuiltins.family(matching: trimmed) ?? .unknown(trimmed)
    }
    return defaultToClaudeWhenEmpty ? .claude : .unknown("")
}

/// Resolves a driver with descriptor priority (`descriptor` first) and built-in/static fallback.
///
/// - Older hubs without `descriptor` behave equivalently to the legacy static predicates.
/// - Newer hubs sending an unknown family (e.g. `"future-driver"`) stay `.unknown("future-driver")`
///   while preserving known presentation/capability fields (`displayName`, `icon`, `uses`, `takeover`, etc.).
nonisolated func resolveDriver(
    descriptor: DriverDescriptorWire? = nil,
    agent: String? = nil,
    sourceKind: String? = nil,
    defaultToClaudeWhenEmpty: Bool = false
) -> ResolvedDriver {
    let family = resolveDriverFamily(
        descriptor: descriptor,
        agent: agent,
        sourceKind: sourceKind,
        defaultToClaudeWhenEmpty: defaultToClaudeWhenEmpty
    )
    let builtin = DriverDescriptorBuiltins.descriptor(forFamily: family)
    let displayName = descriptor?.effectiveDisplayName ?? builtin?.effectiveDisplayName
    let icon = descriptor?.icon ?? builtin?.icon
    let brand = descriptor?.brand ?? builtin?.brand
    let brandAsset: String? = if let wireIcon = descriptor?.icon {
        DriverDescriptorBuiltins.brandAsset(for: wireIcon)
    } else if let builtinIcon = builtin?.icon {
        DriverDescriptorBuiltins.brandAsset(for: builtinIcon)
    } else {
        nil
    }

    let refusesStartPermissionModes = descriptor?.refusesStartPermissionModes
        ?? builtin?.refusesStartPermissionModes
        ?? false
    let permissionModes: [DriverPermissionMode]? = if refusesStartPermissionModes {
        []
    } else {
        descriptor?.knownPermissionModes ?? builtin?.knownPermissionModes
    }
    let effortLevels = descriptor?.knownEffortLevels ?? builtin?.knownEffortLevels
    let allowAutoEffort = descriptor?.allowAutoEffort ?? builtin?.allowAutoEffort ?? false

    return ResolvedDriver(
        family: family,
        wireDescriptor: descriptor,
        effectiveDescriptor: descriptor ?? builtin,
        displayName: displayName,
        icon: icon,
        brand: brand,
        brandAsset: brandAsset,
        permissionModes: permissionModes,
        refusesStartPermissionModes: refusesStartPermissionModes,
        effortLevels: effortLevels,
        allowAutoEffort: allowAutoEffort,
        uses: descriptor?.uses ?? builtin?.uses,
        dispatch: descriptor?.dispatch ?? builtin?.dispatch,
        runtime: descriptor?.runtime ?? builtin?.runtime,
        behaviors: descriptor?.behaviors ?? builtin?.behaviors,
        takeover: descriptor?.takeover ?? builtin?.takeover
    )
}
