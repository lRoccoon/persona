import PersonaModuleAPI
import SwiftUI

/// Pure decisions behind an Assistant conversation's model sheet (#6542; the hub's per-conversation pick is #5033): what the next
/// message runs on, where that comes from, and the pick a row keeps. No UI types, so the logic is unit-tested on its own.
nonisolated enum AssistantModelChoice {
    /// Where the setup the next message runs on comes from.
    enum Source: Equatable {
        /// The conversation's own pick (`model_pick`).
        case pick
        /// The effective value of the model purpose this conversation follows.
        case defaultValue
        /// Another Persona conversation keeps the setup it started with.
        case own
        /// Only what the running process last reported, while the picker has not answered.
        case running
    }

    /// Which setup a conversation with no saved pick runs on. Main chat follows `assistant.main`; direction leaders and
    /// task conversations follow the shared `assistant` default; the background supervisor has `assistant.supervise`;
    /// every other Persona conversation keeps its own setup.
    enum DefaultRule: Equatable {
        case main, assistant, own, supervise

        /// Only Main chat overlays the independent `assistant.main` binding on top of the shared `assistant` catalog.
        var usesMainPurpose: Bool { self == .main }
    }

    /// One passthrough route exposed from `GET /api/v1/execution/catalog` (`execution:<channel>:<runtime>`).
    struct ExecutionRoute: Identifiable, Equatable, Hashable, Sendable {
        var id: String
        var channel: String
        var runtime: String
        var title: String
        var models: [AgentModel]
    }

    /// What the conversation's next message runs on.
    struct Effective: Equatable {
        var launcher: String
        /// Nil: the launcher's own default model.
        var model: String?
        var effort: String?
        var source: Source
        var runtime: String? = nil
        var channel: String? = nil
        var picked: Bool { source == .pick }
        /// Canonical picker identity: concrete launcher name, else synthetic `execution:<channel>:<runtime>`.
        var providerID: String {
            if !launcher.isEmpty { return launcher }
            if let channel = channel?.emptyAsNil, let runtime = runtime?.emptyAsNil {
                return AssistantModelChoice.executionProviderID(channel: channel, runtime: runtime)
            }
            return channel?.emptyAsNil ?? runtime?.emptyAsNil ?? ""
        }
    }

    /// The setup the next message runs on, as the hub decides it (the web's `assistantSetup`). A pick wins; with none,
    /// the conversation's default rule decides between Main chat (`assistant.main`), shared `assistant`,
    /// `assistant.supervise`, and what a side chat started with — keeping a running session's own setup when a
    /// configured default runs another engine or connection. Before the picker answers, the running session is all there is.
    static func effective(session: Session?, response: APIClient.LaunchersResponse?,
                          rule: DefaultRule = .main, superviseResponse: APIClient.LaunchersResponse? = nil) -> Effective {
        if let session, !(session.modelPick?.hasSelection ?? false), rule != .own {
            let def = configuredDefault(rule: rule, response: response, superviseResponse: superviseResponse)
            if let defLauncher = def?.launcher?.emptyAsNil,
               defaultConflictsWithRunningSession(session: session, defaultLauncher: defLauncher, response: response) {
                return Effective(
                    launcher: sessionActualLauncher(session) ?? "claude",
                    model: session.shownModel,
                    effort: session.effort?.emptyAsNil,
                    source: .own
                )
            }
        }
        return effective(launcher: session?.launcher, model: session?.shownModel, effort: session?.effort,
                         pick: session?.modelPick, response: response, rule: rule, superviseResponse: superviseResponse)
    }

    /// The launcher a running Persona session actually uses: its reported launcher, else its runtime instance or
    /// non-Claude engine (matching Web's `sessionActualLauncher`).
    static func sessionActualLauncher(_ session: Session) -> String? {
        if let launcher = session.launcher?.emptyAsNil { return launcher }
        if session.sourceKind == "runtime", let instance = session.sourceInstanceID?.emptyAsNil { return instance }
        if session.isCodex { return "codex" }
        if let kind = engine(sessionEngine(session)), kind != "claude" { return kind }
        return nil
    }

    private static func defaultConflictsWithRunningSession(
        session: Session,
        defaultLauncher: String,
        response: APIClient.LaunchersResponse?
    ) -> Bool {
        if let actual = sessionActualLauncher(session), actual == defaultLauncher { return false }
        if let target = response?.launchers.first(where: { $0.name == defaultLauncher }) {
            // Another local Antigravity command as the default is not what the conversation runs on: it stays on its own
            // command until the hub moves it, on a later message if at all.
            return session.sourceInstanceID == "agy" || switchNeeded(session: session, target: target)
        }
        if let unavailable = response?.unavailable?.first(where: { $0.name == defaultLauncher }) {
            let targetAgent = providerAgent(unavailable.agent, provider: unavailable.name) ?? unavailable.name
            return isOtherEngine(sessionAgent: sessionEngine(session), launcherAgent: targetAgent)
        }
        if let targetKind = engine(defaultLauncher) {
            return isOtherEngine(sessionAgent: sessionEngine(session), launcherAgent: targetKind)
        }
        return false
    }

    /// Core resolution on plain fields, so the rule is unit-tested without building a whole `Session`.
    static func effective(launcher: String?, model: String?, effort: String?, pick: ModelPick?,
                          response: APIClient.LaunchersResponse?, rule: DefaultRule = .main,
                          superviseResponse: APIClient.LaunchersResponse? = nil) -> Effective {
        if let pick, pick.hasSelection {
            return Effective(launcher: pick.launcher, model: pick.model?.emptyAsNil,
                             effort: pick.effort?.emptyAsNil ?? effort, source: .pick,
                             runtime: pick.runtime?.emptyAsNil, channel: pick.channel?.emptyAsNil)
        }
        if rule == .own {
            // A side conversation does not silently change when Main chat's setting changes. Its session's launcher
            // and model remain authoritative, including before or without a picker answer.
            return Effective(launcher: launcher?.emptyAsNil ?? "claude", model: model?.emptyAsNil,
                             effort: effort?.emptyAsNil, source: .own)
        }
        let def = configuredDefault(rule: rule, response: response, superviseResponse: superviseResponse)
        let provider = def?.launcher?.emptyAsNil
            ?? launcher?.emptyAsNil
            ?? "claude"
        // The default's model only names a running one while the session is on the same launcher, the web's rule too.
        let defaultModel = def?.model?.emptyAsNil
            ?? (launcher == provider ? model : nil)
        return Effective(launcher: provider, model: defaultModel,
                         effort: def?.effort?.emptyAsNil ?? effort,
                         source: response == nil ? .running : .defaultValue)
    }

    /// Which way back the model-route remedy names: these conversations follow a default; a side conversation undoes its pick.
    static func followsDefault(isMain: Bool, supervisor: Bool, leader: Bool, origin: String?) -> Bool {
        isMain || supervisor || leader || origin == "task"
    }

    static func defaultRule(isMain: Bool, supervisor: Bool, leader: Bool, origin: String?) -> DefaultRule {
        if isMain { return .main }
        if supervisor { return .supervise }
        return (leader || origin == "task") ? .assistant : .own
    }

    /// Whether the hub calls this session a Persona Assistant conversation: Main chat's key or the `assistant` flag on
    /// the session row. Leaders, the supervisor and task conversations carry that flag too (#9248).
    static func isAssistantSession(isMain: Bool, sessionAssistant: Bool) -> Bool { isMain || sessionAssistant }

    /// Whether a page shows a Persona Assistant conversation: the Assistant page's style, or an Assistant session
    /// opened from the Agents page. A leader, supervisor or task conversation opened with `ChatView(style: .dev)` is the
    /// same conversation as on the Assistant page, so its model pick, composer menu and model-route remedy stay
    /// available (the web routes an assistant conversation to its Persona page, where they are on).
    /// An ordinary Agent session stays `false` in every style.
    static func isAssistantConversation(pageIsAssistant: Bool, isMain: Bool, sessionAssistant: Bool) -> Bool {
        pageIsAssistant || isAssistantSession(isMain: isMain, sessionAssistant: sessionAssistant)
    }

    /// Every Assistant conversation may choose its own model on a hub that keeps picks; main-chat identity is irrelevant.
    static func pickerAvailable(assistant: Bool, keepsPick: Bool) -> Bool { assistant && keepsPick }

    /// The shared catalog owns eligibility; only the main-purpose default is overlaid.
    static func mainCatalog(shared: APIClient.LaunchersResponse, own: APIClient.LaunchersResponse) -> APIClient.LaunchersResponse {
        var result = shared
        result.default = own.default ?? shared.default
        return result
    }

    /// The model id ticked for `launcher` in the sheet: nil when the setup runs on another launcher, "" on its Default
    /// row, else the picked model's id. A hub-resolved model also ticks its alias row.
    static func selectedModel(_ e: Effective, launcher: String, aliases: [String: String] = [:],
                              configuredModel: String? = nil) -> String? {
        guard e.launcher == launcher else { return nil }
        let model = e.model?.emptyAsNil
        guard let model else { return configuredModel?.emptyAsNil ?? "" }
        return aliases[model.lowercased()] ?? model
    }

    /// Resolved-ID → row-ID lookup, built once when a catalog lands rather than searched in a view's body.
    static func selectionAliases(_ list: LauncherModels?) -> [String: String] {
        var out: [String: String] = [:]
        for model in list?.models ?? [] {
            let row = model.isDefault ? "" : model.id
            let key = model.id.lowercased()
            if out[key] == nil || !model.isDefault { out[key] = row }
            if let resolved = model.resolved {
                // Default and its concrete alias often resolve to the same ID: the concrete alias wins, as on the web.
                let resolvedKey = resolved.lowercased()
                if out[resolvedKey] == nil || !model.isDefault { out[resolvedKey] = row }
            }
        }
        // Folded spellings select their containing row too. IDs and resolved values win over aliases, including a
        // synthetic collision where an early alias is also a later row's own ID; aliases never become new rows.
        for model in list?.models ?? [] {
            let row = model.isDefault ? "" : model.id
            for alias in model.aliases ?? [] {
                let key = alias.lowercased()
                if out[key] == nil { out[key] = row }
            }
        }
        return out
    }

    /// The engine the existing conversation actually runs on, including Codex threads identified by their source and
    /// runtime sessions that omit `agent`.
    static func sessionEngine(_ session: Session?) -> String? {
        guard let session else { return nil }
        if session.isCodex { return "codex" }
        if session.agent?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty != false,
           session.sourceKind == "runtime" {
            return session.launcher?.emptyAsNil ?? session.sourceInstanceID?.emptyAsNil
        }
        return providerAgent(session.agent, provider: session.launcher ?? "")
    }

    /// The engine a launcher runs, resolving Paseo's generic engine tag to its concrete provider name.
    static func launcherEngine(_ target: Launcher) -> String? {
        providerAgent(target.runtimeAgent, provider: target.name)
    }

    private static func configuredDefault(
        rule: DefaultRule,
        response: APIClient.LaunchersResponse?,
        superviseResponse: APIClient.LaunchersResponse?
    ) -> LauncherDefault? {
        switch rule {
        case .main, .assistant: response?.default
        case .supervise:
            // Nil means the separate purpose has not answered yet, so the shared assistant default remains the temporary
            // inherited value. An answered purpose with no default falls back to the session, never to an unrelated model.
            superviseResponse.map(\.default) ?? (superviseResponse == nil ? response?.default : nil)
        case .own: nil
        }
    }

    /// Whether a launcher is a runtime-sourced connection (neither a native machine launcher nor a Persona-managed
    /// provider), matching Web's `isRuntimeLauncher` and server `RuntimeSource`.
    static func isRuntimeLauncher(_ target: Launcher) -> Bool {
        !["persona", LegacyNames.product].contains(target.source ?? "")
            && !["", "zshrc", "path", "builtin"].contains(target.source ?? "")
    }

    /// Matches Web's explicit-switch rule: another runtime, another runtime instance, or a different connection
    /// identity needs staging even when both sides happen to run the same engine kind.
    static func switchNeeded(session: Session, target: Launcher) -> Bool {
        if session.launcher == target.name { return false }
        if AgyAccountChoice.isManaged(session.launcher) || AgyAccountChoice.isManaged(target.name) { return true }
        if agentID(sessionEngine(session)) != agentID(launcherEngine(target)) { return true }
        let extensionPrefix = "persona_ext_"
        if session.launcher?.hasPrefix(extensionPrefix) == true || target.name.hasPrefix(extensionPrefix) { return true }
        let runtimeTarget = isRuntimeLauncher(target)
        if session.sourceKind == "runtime" {
            // Local Antigravity commands share one companion. The hub checks that it can take the conversation before it
            // keeps the pick, and asks for a switch when it can't. It checks only a session it knows to be Antigravity.
            if session.sourceInstanceID == "agy", !runtimeTarget, agentID(session.agent) == "agy" { return false }
            return !runtimeTarget || session.sourceInstanceID != target.source
        }
        return runtimeTarget
    }

    /// Whether a launcher section shows a synthesized Default row: always for the current effective setup when the
    /// catalog has no Default entry and no configured model, and for a runtime launcher whose loaded catalog is empty
    /// with no configured model so users can still select or switch to it (#31512).
    static func showsDefaultRow(
        _ launcher: Launcher,
        models: [AgentModel],
        configured: ConfiguredFallback?,
        listLoaded: Bool,
        selected: String?
    ) -> Bool {
        guard configured == nil, !models.contains(where: { $0.isDefault }) else { return false }
        if selected != nil { return true }
        return listLoaded && models.isEmpty && isRuntimeLauncher(launcher)
    }

    /// The reachable default launcher a conversation can switch to when it has no saved pick and its current setup is
    /// not already following that default (for example, from the missing-launcher card when a runtime or cross-engine
    /// default keeps the running session as `.own`).
    static func reachableDefaultLauncher(
        session: Session?,
        effective: Effective,
        response: APIClient.LaunchersResponse?,
        rule: DefaultRule,
        superviseResponse: APIClient.LaunchersResponse? = nil,
        canSwitch: Bool,
        supervisionRequired: Bool
    ) -> Launcher? {
        guard !effective.picked, rule != .own,
              let defLauncher = configuredDefault(rule: rule, response: response, superviseResponse: superviseResponse)?
                  .launcher?.emptyAsNil,
              defLauncher != effective.launcher,
              let target = response?.launchers.first(where: { $0.name == defLauncher }) else {
            return nil
        }
        if !canSwitch,
           session?.launcher != target.name,
           isOtherEngine(sessionAgent: sessionEngine(session), launcherAgent: launcherEngine(target)) {
            return nil
        }
        if supervisionIneligible(supervisionRequired: supervisionRequired, launcher: target, effective: effective) {
            return nil
        }
        return target
    }

    /// Web's descriptive picker eligibility; the hub re-attests it before executing the switch. Native Claude Code and
    /// Codex keep their existing behavior. Every other launcher (including Persona-managed Antigravity) needs both
    /// Assistant and explicit supervision support (`web/src/lib/launcher-supervision.ts`).
    static func launcherSupervisionPolicy(_ target: Launcher) -> Bool {
        guard !target.name.isEmpty, !target.name.hasPrefix("persona_ext_") else { return false }
        let source = target.source ?? ""
        let native = source.isEmpty || ["zshrc", "path", "builtin", "persona", LegacyNames.product].contains(source)
        let rawAgent = target.runtimeAgent?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if native {
            if rawAgent.isEmpty { return true }
            let kind = agentID(rawAgent)
            if kind == "claude" || kind == "codex" { return true }
        }
        return target.assistant == true && target.supervisionPolicy == true
    }

    /// Whether a synthetic `execution:<channel>:<runtime>` passthrough route attests supervision support (matching Web's
    /// `routeSupervisionPolicy`).
    static func routeSupervisionPolicy(_ runtime: String?) -> Bool {
        let trimmed = runtime?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard !trimmed.isEmpty else { return false }
        let kind = agentID(trimmed)
        return kind == "claude" || kind == "codex"
    }

    /// Upfront supervision gate for a concrete launcher: disabled when the conversation requires supervision and the
    /// launcher does not attest it, except the conversation's currently active launcher stays selectable (matching Web).
    static func supervisionIneligible(
        supervisionRequired: Bool,
        launcher: Launcher,
        effective: Effective
    ) -> Bool {
        guard supervisionRequired, !launcherSupervisionPolicy(launcher) else { return false }
        return launcher.name != effective.providerID
    }

    /// Upfront supervision gate for a passthrough execution route: disabled when supervision is required and the
    /// route's runtime does not attest it, except the conversation's currently active route stays selectable.
    static func routeSupervisionIneligible(
        supervisionRequired: Bool,
        route: ExecutionRoute,
        effective: Effective
    ) -> Bool {
        guard supervisionRequired, !routeSupervisionPolicy(route.runtime) else { return false }
        return !isCurrentRoute(route, effective: effective)
    }

    /// Explicit-switch check for both concrete launchers and 4D execution-route picks where `pick.launcher` is empty
    /// (matching Web's `assistantSpecSwitchNeeded`).
    static func specSwitchNeeded(
        session: Session,
        pick: ModelPick,
        target: Launcher?,
        targetEngine: String?
    ) -> Bool {
        if let target {
            return switchNeeded(session: session, target: target)
        }
        let engine = targetEngine?.emptyAsNil ?? pick.runtime?.emptyAsNil ?? ""
        if !engine.isEmpty, agentID(sessionEngine(session)) != agentID(engine) {
            return true
        }
        if session.launcher?.hasPrefix("persona_ext_") == true { return true }
        if session.sourceKind == "runtime", (pick.runtime?.emptyAsNil != nil || pick.channel?.emptyAsNil != nil) {
            if session.sourceInstanceID == "agy", agentID(engine) == "agy", agentID(session.agent) == "agy",
               !AgyAccountChoice.isManaged(session.launcher),
               pick.channel?.hasPrefix("shell:agy@") != true { return false }
            if let channel = pick.channel?.emptyAsNil, channel != session.sourceInstanceID {
                return true
            }
        }
        return false
    }

    /// Synthetic picker prefix for passthrough execution routes (`web/src/lib/execution-id.ts`).
    static let executionProviderPrefix = "execution:"

    private static let executionComponentAllowed: CharacterSet = {
        var set = CharacterSet.alphanumerics
        set.insert(charactersIn: "-_.!~*'()")
        return set
    }()

    static func isExecutionProviderID(_ id: String?) -> Bool {
        id?.hasPrefix(executionProviderPrefix) == true
    }

    static func executionProviderID(channel: String, runtime: String) -> String {
        let encChannel = channel.addingPercentEncoding(withAllowedCharacters: executionComponentAllowed) ?? channel
        let encRuntime = runtime.addingPercentEncoding(withAllowedCharacters: executionComponentAllowed) ?? runtime
        return "\(executionProviderPrefix)\(encChannel):\(encRuntime)"
    }

    static func parseExecutionProviderID(_ id: String?) -> (channel: String, runtime: String)? {
        guard let id, id.hasPrefix(executionProviderPrefix) else { return nil }
        let rest = id.dropFirst(executionProviderPrefix.count)
        guard let sep = rest.firstIndex(of: ":"), sep > rest.startIndex else { return nil }
        let next = rest.index(after: sep)
        guard next < rest.endIndex else { return nil }
        guard let channel = String(rest[..<sep]).removingPercentEncoding,
              let runtime = String(rest[next...]).removingPercentEncoding,
              !channel.isEmpty, !runtime.isEmpty else {
            return nil
        }
        return (channel, runtime)
    }

    static func isCurrentRoute(_ route: ExecutionRoute, effective: Effective) -> Bool {
        if effective.providerID == route.id { return true }
        if let ch = effective.channel?.emptyAsNil, let rt = effective.runtime?.emptyAsNil {
            return ch == route.channel && agentID(rt) == agentID(route.runtime)
        }
        return false
    }

    static func selectedRouteModel(_ e: Effective, route: ExecutionRoute) -> String? {
        guard isCurrentRoute(route, effective: e) else { return nil }
        return e.model?.emptyAsNil ?? ""
    }

    /// Derives passthrough managed routes from `ExecutionCatalog` for `machine` (matching Web's
    /// `passthroughModelProviders`).
    static func passthroughRoutes(catalog: ExecutionCatalog?, machine: String?) -> [ExecutionRoute] {
        guard let catalog else { return [] }
        let machineEntry = machine.flatMap { id in catalog.machines.first { $0.machine == id } }
        let allowedChannels = machineEntry?.channels.map(Set.init)
        var routes: [ExecutionRoute] = []
        for channel in catalog.channels {
            if let allowedChannels, !allowedChannels.contains(channel.name) { continue }
            guard channel.kind == "managed" else { continue }
            let policyMode = channel.modelPolicy?.mode ?? ((channel.models?.isEmpty ?? true) ? "passthrough" : "fixed")
            guard policyMode == "passthrough" else { continue }
            let chLabel = channel.displayName?.emptyAsNil ?? channel.name
            for runtime in channel.runtimes ?? [] where !runtime.isEmpty {
                let models: [AgentModel] = (channel.models ?? []).compactMap { model in
                    guard passthroughModelCompatible(catalog: catalog, channel: channel, runtime: runtime, model: model) else {
                        return nil
                    }
                    let title = model.name?.emptyAsNil ?? SessionModes.modelName(model.canonical) ?? model.canonical
                    return AgentModel(id: model.canonical, name: title, efforts: model.efforts, defaultEffort: model.defaultEffort)
                }
                routes.append(ExecutionRoute(
                    id: executionProviderID(channel: channel.name, runtime: runtime),
                    channel: channel.name,
                    runtime: runtime,
                    title: "\(chLabel) · \(runtimeLabel(runtime))",
                    models: models
                ))
            }
        }
        return routes
    }

    private static func passthroughModelCompatible(
        catalog: ExecutionCatalog,
        channel: ExecutionChannelSupply,
        runtime: String,
        model: ExecutionChannelModel
    ) -> Bool {
        let verdicts = (catalog.verdicts ?? []).filter {
            $0.spec.channel == channel.name && $0.spec.runtime == runtime && $0.spec.model == model.canonical
        }
        if !verdicts.isEmpty {
            return verdicts.contains { $0.level != "blocked" }
        }
        let protocols = catalog.runtimes.first(where: { $0.runtime == runtime })?.protocols ?? []
        if let edges = model.edges, !edges.isEmpty, !protocols.isEmpty {
            return edges.contains { protocols.contains($0.protocol) }
        }
        return true
    }

    static func runtimeEfforts(catalog: ExecutionCatalog?, runtime: String?) -> [String]? {
        guard let runtime = runtime?.trimmingCharacters(in: .whitespacesAndNewlines).emptyAsNil else { return nil }
        let target = agentID(runtime)
        return catalog?.runtimes.first(where: { agentID($0.runtime) == target })?.efforts
    }

    /// Resolves the thinking effort to send when picking or switching to `targetEngine` / `targetModel`.
    /// Cross-engine switches only carry `currentEffort` when the target model or runtime explicitly advertises it;
    /// incompatible or unverified efforts are cleared (`nil`) so the target engine uses its own default.
    static func resolvedEffort(
        currentEffort: String?,
        currentEngine: String?,
        targetEngine: String?,
        targetModel: AgentModel?,
        targetRuntimeEfforts: [String]?
    ) -> String? {
        guard let effort = currentEffort?.trimmingCharacters(in: .whitespacesAndNewlines).emptyAsNil,
              effort != "auto" else {
            return nil
        }
        let targetKind = targetEngine?.trimmingCharacters(in: .whitespacesAndNewlines).emptyAsNil.map { agentID($0) }
        let sameEngine: Bool
        if let currentEngine = currentEngine?.trimmingCharacters(in: .whitespacesAndNewlines).emptyAsNil,
           let targetKind {
            sameEngine = agentID(currentEngine) == targetKind
        } else {
            sameEngine = false
        }
        if let modelEfforts = targetModel?.selectableEfforts {
            return modelEfforts.contains(effort) ? effort : nil
        }
        // A non-custom catalog row with no advertised efforts does not take thinking effort.
        if let targetModel, !targetModel.custom {
            return nil
        }
        // An Antigravity effort-suffixed variant carries its effort in the model ID itself.
        if targetKind == "agy", targetModel?.defaultEffort?.emptyAsNil != nil {
            return nil
        }
        if let runtimeEfforts = targetRuntimeEfforts {
            return runtimeEfforts.contains(effort) ? effort : nil
        }
        return sameEngine ? effort : nil
    }

    static func runtimeLabel(_ runtime: String) -> String {
        switch agentID(runtime) {
        case "claude": "Claude Code"
        case "codex": "Codex"
        case "agy": "Antigravity"
        case "omp": "Oh My Pi"
        case "pi": "Pi"
        case "grok": "Grok"
        default: otherEngineName(runtime)
        }
    }

    private static func providerAgent(_ raw: String?, provider: String) -> String? {
        raw?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "paseo" && !provider.isEmpty ? provider : raw
    }

    /// Server-recognized assistant conversation engine kinds (`server/internal/assistant/models/launcher_kind.go`).
    private static let knownEngines: Set<String> = [
        "claude", "codex", "agy", "pi", "opencode", "omp", "dsh",
        "grok", "gemini", "qwen", "kimi", "droid", "cursor", "traex",
    ]

    private static let engineAliases: [String: String] = [
        "claudecode": "claude",
        "codexcli": "codex",
        "antigravity": "agy",
        "antigravitycli": "agy",
        "googleantigravity": "agy",
        "geminicli": "gemini",
        "cursoragent": "cursor",
        "piweb": "pi",
        "trae": "traex",
        "traecli": "traex",
        "traeagent": "traex",
        "ohmypi": "omp",
        "deepseek": "dsh",
        "deepseekharness": "dsh",
        "grokbuild": "grok",
        "grokchat": "grok",
        "grokcli": "grok",
        "kimicli": "kimi",
    ]

    /// The same runtime aliases Web and the server fold before comparing two engines. Unknown runtime IDs remain
    /// distinct values.
    static func agentID(_ raw: String?) -> String {
        let id = raw?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() ?? ""
        let key = id.filter { !$0.isWhitespace && $0 != "." && $0 != "_" && $0 != "-" }
        return engineAliases[key] ?? (id.isEmpty ? "claude" : id)
    }

    /// An existing conversation keeps its known engine when switching is unavailable, matching the hub and web
    /// (`server/internal/assistant/models/launcher_kind.go`). Unknown runtimes stay selectable so nothing is refused on a
    /// guess; the hub remains authoritative.
    static func isOtherEngine(sessionAgent: String?, launcherAgent: String?) -> Bool {
        guard let session = engine(sessionAgent), let launcher = engine(launcherAgent, nilIsClaude: true) else { return false }
        return session != launcher
    }

    /// A locked launcher keeps only its default entry, as on the web. Its lock explains why concrete model IDs are absent;
    /// choosing no model remains valid and the hub accepts it.
    static func visibleModels(_ list: LauncherModels?) -> [AgentModel] {
        (list?.models ?? []).filter { list?.locked == nil || $0.isDefault }
    }

    /// The configured-model row for an empty catalog. A locked launcher's configured model is sent as Default (nil),
    /// because the hub accepts the launcher's own fixed model only without an overriding model ID.
    struct ConfiguredFallback: Equatable {
        var id: String
        var sendsDefault: Bool
    }

    /// The configured-model row for a launcher with no readable catalog or no models of its own.
    static func configuredFallback(_ launcher: Launcher, models: [AgentModel], locked: String?) -> ConfiguredFallback? {
        guard models.isEmpty, let id = launcher.model?.emptyAsNil, id != "默认" else { return nil } // i18n-ignore: legacy wire value, never displayed
        return ConfiguredFallback(id: id, sendsDefault: locked != nil)
    }

    /// The user-facing destination in the cross-engine warning, normalized across runtime aliases and case variants.
    static func otherEngineName(_ runtimeAgent: String?) -> String {
        let trimmed = runtimeAgent?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if let kind = engine(trimmed.isEmpty ? nil : trimmed, nilIsClaude: true) {
            switch kind {
            case "claude": return "Claude Code"
            case "codex": return "Codex"
            case "agy": return "Antigravity CLI"
            case "gemini": return "Gemini CLI"
            case "cursor": return "Cursor"
            case "omp": return "Oh My Pi"
            case "traex": return Session.traeCLIName
            case "opencode": return "opencode"
            case "pi": return "pi"
            case "dsh": return "DSH"
            case "grok": return "Grok"
            case "qwen": return "Qwen"
            case "kimi": return "Kimi"
            case "droid": return "Droid"
            default: break
            }
        }
        return trimmed.isEmpty ? "Claude Code" : trimmed
    }

    private static func engine(_ raw: String?, nilIsClaude: Bool = false) -> String? {
        guard let raw else {
            return nilIsClaude ? "claude" : nil
        }
        let id = agentID(raw)
        return knownEngines.contains(id) ? id : nil
    }

    /// The pick a row keeps: nil for the setup already in force (the hub would store a no-op). A Default row sends no
    /// model; `effort` carries the setup's current effort so the pick keeps it. Resolved aliases and a configured
    /// fallback are compared by what runs, not just by their spelling, so tapping the current row never pins a default.
    static func pick(launcher: String, model: String?, effort: String?, current: Effective,
                     aliases: [String: String] = [:], configuredModel: String? = nil,
                     configuredIsDefault: Bool = false) -> ModelPick? {
        let sentModel = model?.emptyAsNil
        if current.launcher == launcher {
            let selected = selectedModel(current, launcher: launcher, aliases: aliases, configuredModel: configuredModel)
            if selected == (sentModel ?? "") { return nil }
            // No catalog: the configured model is what this launcher's default already runs.
            if let sentModel, current.model?.emptyAsNil == nil, sentModel == configuredModel?.emptyAsNil { return nil }
            // A locked configured row is the same Default choice, not an override with a concrete ID.
            if configuredIsDefault, sentModel == nil, selected == configuredModel?.emptyAsNil { return nil }
        }
        return ModelPick(launcher: launcher, model: sentModel, effort: effort?.emptyAsNil)
    }

    /// The short name the composer button shows for the effective setup: the picked/configured model, else the
    /// launcher's own model, else just the launcher (or execution route label).
    static func displayName(_ e: Effective, response: APIClient.LaunchersResponse?,
                            catalog: ExecutionCatalog? = nil) -> String? {
        let matched = response?.launchers.first { $0.name == e.launcher }
        let id = e.model?.emptyAsNil ?? matched?.model?.emptyAsNil
        if let named = id.flatMap({ SessionModes.modelName($0) }) { return named }
        if let title = matched?.title { return title }
        if !e.launcher.isEmpty { return Launcher.builtinTitle(name: e.launcher) }
        if let channel = e.channel?.emptyAsNil {
            let chLabel = catalog?.channels.first(where: { $0.name == channel })?.displayName?.emptyAsNil ?? channel
            if let rt = e.runtime?.emptyAsNil { return "\(chLabel) · \(runtimeLabel(rt))" }
            return chLabel
        }
        return e.runtime?.emptyAsNil.map(runtimeLabel)
    }
}

private extension String {
    // Read by the nonisolated `AssistantModelChoice`; the app target's default would make it main-actor only.
    nonisolated var emptyAsNil: String? { isEmpty ? nil : self }
}

/// What became of a conversation model pick sent with PUT …/model (the web panel's `keepPick`: saved, "handoff", failed).
nonisolated enum ConversationModelKeep: Equatable, Sendable {
    /// The hub kept the pick.
    case saved
    /// The hub kept nothing (`delivered: none`) because this pick needs an explicit connection switch with a handoff
    /// (`explicit_switch_required`, for example a same-engine pick that would leave a managed private profile). The
    /// panel offers that switch instead of an error; nothing was shown.
    case handoffRequired
    /// The hub refused the pick, or could not be reached; its words were shown.
    case failed

    /// How a refused pick ends. Only a conversation that can switch hands off, and only when the hub says it delivered
    /// nothing; the client cannot predict this refusal, so it follows the hub's answer. Every other refusal is an error.
    static func refused(_ error: Error, canSwitch: Bool) -> ConversationModelKeep {
        guard canSwitch, let refusal = error as? APIError,
              refusal.fields["reason"] == "explicit_switch_required",
              refusal.fields["delivered"] == "none" else { return .failed }
        return .handoffRequired
    }
}

/// Follows the switches the server took to their ends (web `followConversationSwitch`).
@MainActor enum SwitchFollower {
    enum End: Equatable { case switched, undone }

    /// The server undoes a switch that is not ready five minutes after it began; the last poll comes after that.
    static let limit: TimeInterval = 330
    /// The operation each conversation is followed to: a later switch ends the follow before it.
    private static var latest: [SessionKey: String] = [:]

    /// Tells `tell` how `accepted` ends, or nothing when this phone can't tell. The new connection takes messages from
    /// "active" on, but the server still undoes the switch when that connection refuses the first one, so this goes on
    /// until the switch is settled. A read that fails says nothing about the switch.
    static func follow(_ accepted: AssistantModelPanelModel.AcceptedSwitch,
                       status: (SessionKey, String) async throws -> APIClient.ConversationSwitchReceipt,
                       now: () -> Date = { .now },
                       pause: (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
                       tell: (End) -> Void) async {
        let began = now()
        var told = false
        latest[accepted.source] = accepted.operationID
        defer { if latest[accepted.source] == accepted.operationID { latest[accepted.source] = nil } }
        while true {
            do { try await pause(.seconds(!told && now().timeIntervalSince(began) < 20 ? 1 : 5)) } catch { return }
            var phase = ""
            do {
                phase = try await status(accepted.source, accepted.operationID).phase
            } catch let error as APIError where [400, 401, 403, 404].contains(error.status) {
                return
            } catch {}
            // A phone that slept, or another switch since, makes this answer old news.
            guard latest[accepted.source] == accepted.operationID, now().timeIntervalSince(began) <= limit else { return }
            switch phase {
            case "rejected":
                tell(.undone)
                return
            case "active", "accepted":
                if !told { tell(.switched) }
                told = true
                if phase == "accepted" { return }
            default: break
            }
        }
    }
}

/// An Assistant conversation's model sheet model (#6542): the assistant computer's picker (`?purpose=assistant`), each launcher's
/// `/model` list, and the picks kept on the hub (#5033).
@Observable
final class AssistantModelPanelModel {
    struct Deps {
        var launchers: (_ machine: MachineRef, _ refresh: Bool) async throws -> APIClient.LaunchersResponse
        var supervise: (_ machine: MachineRef, _ refresh: Bool) async throws -> APIClient.LaunchersResponse = { _, _ in
            APIClient.LaunchersResponse(launchers: [], default: nil, unavailable: nil)
        }
        var models: (_ machine: MachineRef, _ launcher: String, _ refresh: Bool) async throws -> LauncherModels
        var executionCatalog: (_ machine: MachineRef) async throws -> ExecutionCatalog? = { _ in nil }
        /// PUT …/model; `canSwitch` lets an `explicit_switch_required` refusal come back as `.handoffRequired`, unshown.
        var keep: (_ key: SessionKey, _ pick: ModelPick, _ canSwitch: Bool) async -> ConversationModelKeep
        var drop: (_ key: SessionKey) async -> Bool
        var canPin: (_ key: SessionKey) -> Bool = { _ in false }
        var pin: (_ key: SessionKey, _ pinned: Bool) async -> Bool = { _, _ in false }
        var canSwitch: (_ key: SessionKey) -> Bool = { _ in false }
        var segments: (_ key: SessionKey) async throws -> APIClient.ConversationSwitchState = { _ in
            throw APIError(status: 409, message: String(localized: "Switching connections is unavailable. Refresh the conversation and try again."))
        }
        var switchStatus: (_ key: SessionKey, _ operationID: String) async throws -> APIClient.ConversationSwitchReceipt = { _, _ in
            throw APIError(status: 503, message: String(localized: "Can't reach the hub"))
        }
        var switchConversation: (_ key: SessionKey, _ request: APIClient.ConversationSwitchRequest) async throws -> APIClient.ConversationSwitchReceipt = { _, _ in
            throw APIError(status: 409, message: String(localized: "Switching connections is unavailable. Refresh the conversation and try again."))
        }
        var refreshAssistant: (_ key: SessionKey) async -> Void = { _ in }
        static func live(for rule: AssistantModelChoice.DefaultRule = .main,
                         isCurrent: @escaping @MainActor @Sendable () -> Bool = { true }) -> Deps {
            let usesMain = rule.usesMainPurpose
            func switchClient(_ key: SessionKey) -> APIClient? {
                guard isCurrent(), AppModel.shared.latest(key)?.unlisted != true, var client = AppModel.shared.api(key.group) else { return nil }
                if let wait = client.requestRoute {
                    client.requestRoute = {
                        let route = try await wait()
                        guard await isCurrent() else { throw CancellationError() }
                        return route
                    }
                }
                return client
            }
            return Deps(
                launchers: { try await AppModel.shared.assistantLaunchers($0, refresh: $1, main: usesMain) },
                supervise: { try await AppModel.shared.assistantLaunchers($0, refresh: $1, purpose: "assistant.supervise") },
                models: { try await AppModel.shared.api($0.group)?.launcherModels(machine: $0.id, launcher: $1, refresh: $2, purpose: "assistant")
                    ?? LauncherModels(agent: "", models: [], locked: nil, machine: nil) },
                executionCatalog: { try await AppModel.shared.api($0.group)?.executionCatalog(machine: $0.id, purpose: "assistant") },
                keep: { await AppModel.shared.keepConversationModel($0, pick: $1, canSwitch: $2) },
                drop: { await AppModel.shared.dropConversationModel($0) },
                canPin: { key in
                    let model = AppModel.shared
                    guard model.pinsConversationModelPick(key.group) else { return false }
                    let placement = model.link(key.group)?.uiPlacementProjection(in: ComposerActionPlacement.region.id)
                    return ComposerActionPlacement.pinConversationModel.shows(in: placement)
                },
                pin: { await AppModel.shared.keepConversationModelPin($0, pinned: $1) },
                canSwitch: { AppModel.shared.features($0.group).contains("assistant_segments") },
                segments: { key in
                    guard let client = switchClient(key) else {
                        throw APIError(status: 503, message: String(localized: "Can't reach the hub"))
                    }
                    return try await client.conversationSwitchState(machine: key.machineID, conversation: key.sessionID)
                },
                switchStatus: { key, operationID in
                    guard let client = switchClient(key) else {
                        throw APIError(status: 503, message: String(localized: "Can't reach the hub"))
                    }
                    return try await client.conversationSwitchStatus(machine: key.machineID, conversation: key.sessionID, operationID: operationID)
                },
                switchConversation: { key, request in
                    guard let client = switchClient(key) else {
                        throw APIError(status: 503, message: String(localized: "Can't reach the hub"), fields: ["delivered": "none"])
                    }
                    return try await client.switchConversation(machine: key.machineID, conversation: key.sessionID, request: request)
                },
                refreshAssistant: { key in
                    guard isCurrent() else { return }
                    let app = AppModel.shared
                    await app.refreshSessionDetail(key, force: true)
                    if isCurrent(), app.hub?.group == key.group { await app.refreshAssistant() }
                })
        }
        static var live: Deps { live(for: .main) }
    }

    let key: SessionKey
    let machine: MachineRef
    let agyProfiles: AgyProfilesModel
    let defaultRule: AssistantModelChoice.DefaultRule
    private(set) var response: APIClient.LaunchersResponse?
    private(set) var products: [Launcher] = []
    private(set) var superviseResponse: APIClient.LaunchersResponse?
    private(set) var executionCatalog: ExecutionCatalog?
    /// Passthrough managed routes derived once from `executionCatalog` (P4: not in `body`).
    private(set) var executionRoutes: [AssistantModelChoice.ExecutionRoute] = []
    private(set) var offeredLauncherNames: Set<String> = []
    private(set) var unavailableLauncherNames: Set<String> = []
    /// Each launcher's `/model` list, by launcher name.
    private(set) var lists: [String: LauncherModels] = [:]
    /// Rows the sheet may offer and resolved-model → row-ID aliases, derived once per answer (P4: not in `body`).
    private(set) var visibleLists: [String: [AgentModel]] = [:]
    private(set) var resolvedAliases: [String: [String: String]] = [:]
    /// Why one launcher's list could not be read (a 404 from an older hub/node leaves it empty, not an error).
    private(set) var listErrors: [String: String] = [:]
    private(set) var loading = false
    private(set) var loadError: String?
    /// The launcher a pick is in flight for, so its rows can dim; nil when idle.
    private(set) var busyLauncher: String?
    // The sheet and the write guard follow live layout changes without changing the saved pick.
    var canPin: Bool { deps.canPin(key) }
    private(set) var pinBusy = false
    private(set) var canSwitch = false
    /// Preloaded from `segments` when opening the panel so ineligible connections grey out upfront.
    private(set) var supervisionRequired = false
    // SwiftUI can write false before or after the button action. This binding owns presentation only.
    var switchConfirmationPresented = false
    private(set) var switchPick: ModelPick?
    private(set) var switchDestination = ""
    private(set) var switchError: String?
    private(set) var switchUncertain = false
    private(set) var switchCheckOnly = false
    private(set) var switching = false
    @ObservationIgnored private var loadGeneration: UInt64 = 0
    @ObservationIgnored private var preparedSwitch: APIClient.ConversationSwitchRequest?
    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private let scopeIsCurrent: @MainActor @Sendable () -> Bool
    @ObservationIgnored var retainForSwitch: ((Bool) -> Void)?
    var isCurrent: Bool { scopeIsCurrent() }

    init(key: SessionKey, machine: MachineRef, defaultRule: AssistantModelChoice.DefaultRule = .main,
         isCurrent: @escaping @MainActor @Sendable () -> Bool = { true }, deps: Deps? = nil) {
        self.key = key
        self.machine = machine
        agyProfiles = AgyProfilesModel(machine: machine)
        self.defaultRule = defaultRule
        scopeIsCurrent = isCurrent
        let resolvedDeps = deps ?? .live(for: defaultRule, isCurrent: isCurrent)
        self.deps = resolvedDeps
        canSwitch = resolvedDeps.canSwitch(key)
    }

    func list(_ launcher: String) -> LauncherModels? { lists[launcher] }
    func models(_ launcher: String) -> [AgentModel] { visibleLists[launcher] ?? [] }
    func selectionAliases(_ launcher: String) -> [String: String] { resolvedAliases[launcher] ?? [:] }
    /// A current provider absent from both lists needs its own explanation and recovery row.
    func isMissing(_ launcher: String) -> Bool {
        response != nil && !offeredLauncherNames.contains(launcher) && !unavailableLauncherNames.contains(launcher)
    }
    func isMissing(_ effective: AssistantModelChoice.Effective) -> Bool {
        if AssistantModelChoice.isExecutionProviderID(effective.providerID) {
            return response != nil && executionCatalog != nil && !executionRoutes.contains(where: { AssistantModelChoice.isCurrentRoute($0, effective: effective) })
        }
        return isMissing(effective.launcher)
    }
    func error(_ launcher: String) -> String? { listErrors[launcher] }
    var unavailable: [UnavailableLauncher] { response?.unavailable ?? [] }

    /// Reads the picker once (alongside `segments` for upfront supervision eligibility and `/execution/catalog` for 4D
    /// passthrough routes), then each launcher's model list in turn; each answer lands as it arrives.
    func load(refresh: Bool = false) async {
        guard refresh || !loading else { return }
        loadGeneration &+= 1
        let generation = loadGeneration
        canSwitch = deps.canSwitch(key)
        loading = true
        loadError = nil
        defer {
            if generation == loadGeneration { loading = false }
        }
        let initialCanSwitch = canSwitch
        async let preloadedSegments: APIClient.ConversationSwitchState? = initialCanSwitch ? readSegments() : nil
        async let preloadedCatalog: ExecutionCatalog? = readExecutionCatalog()
        do {
            let r = try await deps.launchers(machine, refresh)
            guard !Task.isCancelled, generation == loadGeneration else { return }
            canSwitch = deps.canSwitch(key)
            response = r
            products = AgyAccountChoice.products(r.launchers)
            agyProfiles.setLaunchers(r.launchers)
            offeredLauncherNames = Set(r.launchers.map(\.name))
            unavailableLauncherNames = Set((r.unavailable ?? []).map(\.name))
            if defaultRule == .supervise {
                let sup = try await deps.supervise(machine, refresh)
                guard !Task.isCancelled, generation == loadGeneration else { return }
                superviseResponse = sup
            }
        } catch {
            guard !error.isCancellation, generation == loadGeneration else { return }
            loadError = error.shown
            return
        }
        let segmentState: APIClient.ConversationSwitchState?
        if initialCanSwitch {
            segmentState = await preloadedSegments
        } else if canSwitch {
            segmentState = await readSegments()
        } else {
            segmentState = nil
        }
        guard !Task.isCancelled, generation == loadGeneration else { return }
        if !canSwitch {
            supervisionRequired = false
        } else if let segmentState {
            supervisionRequired = segmentState.supervisionRequired == true
        }
        let catalog = await preloadedCatalog
        guard !Task.isCancelled, generation == loadGeneration else { return }
        if let catalog {
            executionCatalog = catalog
            executionRoutes = AssistantModelChoice.passthroughRoutes(catalog: catalog, machine: machine.id)
        } else if executionCatalog == nil {
            executionRoutes = []
        }
        for launcher in response?.launchers ?? [] {
            guard !Task.isCancelled, generation == loadGeneration else { return }
            await readList(launcher, refresh: refresh, generation: generation)
        }
    }

    private func readSegments() async -> APIClient.ConversationSwitchState? {
        do {
            return try await deps.segments(key)
        } catch {
            return nil
        }
    }

    private func readExecutionCatalog() async -> ExecutionCatalog? {
        do {
            return try await deps.executionCatalog(machine)
        } catch {
            return nil
        }
    }

    private func readList(_ launcher: Launcher, refresh: Bool = false, generation: UInt64) async {
        let name = launcher.name
        do {
            let answer = try await deps.models(machine, name, refresh)
            guard !Task.isCancelled, generation == loadGeneration else { return }
            lists[name] = answer
            visibleLists[name] = AssistantModelChoice.visibleModels(answer)
            resolvedAliases[name] = AssistantModelChoice.selectionAliases(answer)
            listErrors[name] = nil
        } catch {
            guard generation == loadGeneration else { return }
            if let e = error as? APIError, e.status == 404 {
                // Older hub/node: no catalog, but the launcher's configured model is still a concrete choice.
                lists[name] = LauncherModels(agent: launcher.runtimeAgent ?? "claude",
                                             models: [], locked: nil, machine: nil)
                visibleLists[name] = []
                resolvedAliases[name] = [:]
                listErrors[name] = nil
                return
            }
            guard !error.isCancellation else { return }
            // Keep the last good rows selectable; the section shows the refresh failure and Retry beside them.
            listErrors[name] = error.shown
        }
    }

    private func currentEngine(session: Session?, effective: AssistantModelChoice.Effective) -> String? {
        if let sessionEngine = AssistantModelChoice.sessionEngine(session) { return sessionEngine }
        if let rt = effective.runtime?.emptyAsNil { return rt }
        if let matched = response?.launchers.first(where: { $0.name == effective.launcher }) {
            return AssistantModelChoice.launcherEngine(matched)
        }
        return effective.launcher.emptyAsNil
    }

    private func targetModel(for launcher: String, model: String?) -> AgentModel? {
        guard let entries = list(launcher)?.models, !entries.isEmpty else { return nil }
        if let id = model?.emptyAsNil {
            let lower = id.lowercased()
            return entries.first { $0.id.lowercased() == lower }
                ?? entries.first { $0.resolved?.lowercased() == lower }
                ?? entries.first { ($0.aliases ?? []).contains { $0.lowercased() == lower } }
        }
        return entries.first(where: \.isDefault)
    }

    func acceptsAccount(_ choice: AgyAccountChoice?, launcher: String, excluding: String?) -> Bool {
        choice == AgyAccountChoice(machine: machine, launcher: launcher)
            && agyProfiles.accounts.canSelect(launcher, excluding: excluding)
    }

    /// Keeps `model` (nil: its default) for `launcher`; returns whether the hub took it.
    func choose(launcher: String, model: String?, session: Session?) async -> Bool {
        guard isCurrent, busyLauncher == nil, !pinBusy, !switchUncertain else { return false }
        if AgyAccountChoice.matches(launcher) {
            guard (session?.executionMachineRef ?? key.machineRef) == machine,
                  agyProfiles.accounts.canSelect(launcher, excluding: nil) else { return false }
        }
        cancelSwitch()
        canSwitch = deps.canSwitch(key)
        let current = AssistantModelChoice.effective(session: session, response: response, rule: defaultRule,
                                                     superviseResponse: superviseResponse)
        let launcherInfo = response?.launchers.first { $0.name == launcher }
        if let launcherInfo,
           AssistantModelChoice.supervisionIneligible(supervisionRequired: supervisionRequired,
                                                      launcher: launcherInfo, effective: current) {
            return false
        }
        let fallback = launcherInfo.flatMap {
            AssistantModelChoice.configuredFallback($0, models: models(launcher), locked: list(launcher)?.locked)
        }
        let sentModel = (fallback?.sendsDefault == true && model?.emptyAsNil == fallback?.id) ? nil : model?.emptyAsNil
        let targetEngine = launcherInfo.flatMap { AssistantModelChoice.launcherEngine($0) }
            ?? list(launcher)?.agent.emptyAsNil
            ?? (session?.launcher == launcher ? AssistantModelChoice.sessionEngine(session) : launcher)
        let sanitizedEffort = AssistantModelChoice.resolvedEffort(
            currentEffort: current.effort,
            currentEngine: currentEngine(session: session, effective: current),
            targetEngine: targetEngine,
            targetModel: targetModel(for: launcher, model: sentModel),
            targetRuntimeEfforts: AssistantModelChoice.runtimeEfforts(catalog: executionCatalog, runtime: targetEngine)
        )
        let switchTarget = ModelPick(launcher: launcher, model: sentModel, effort: sanitizedEffort)
        let destination = launcherInfo?.title ?? Launcher.builtinTitle(name: launcher)
        if let session, let launcherInfo, AssistantModelChoice.switchNeeded(session: session, target: launcherInfo) {
            if canSwitch {
                return offerSwitch(switchTarget, to: destination) // Confirmation, not a model pick, owns the explicit operation.
            }
            if AgyAccountChoice.matches(launcher) || AssistantModelChoice.isOtherEngine(
                sessionAgent: AssistantModelChoice.sessionEngine(session),
                launcherAgent: AssistantModelChoice.launcherEngine(launcherInfo)
            ) {
                return false // Cross-engine PUT /model would always return 409 launcher_other_kind.
            }
        }
        guard let pick = AssistantModelChoice.pick(launcher: launcher, model: model, effort: sanitizedEffort, current: current,
                                                   aliases: selectionAliases(launcher), configuredModel: fallback?.id,
                                                   configuredIsDefault: fallback?.sendsDefault == true) else { return true }
        busyLauncher = launcher
        defer { busyLauncher = nil }
        return await keep(pick, switchTarget: switchTarget, destination: destination)
    }

    /// Keeps or switches to a 4D passthrough execution route (`execution:<channel>:<runtime>`).
    func chooseRoute(_ route: AssistantModelChoice.ExecutionRoute, model: String?, session: Session?) async -> Bool {
        guard isCurrent, busyLauncher == nil, !pinBusy, !switchUncertain else { return false }
        cancelSwitch()
        canSwitch = deps.canSwitch(key)
        let current = AssistantModelChoice.effective(session: session, response: response, rule: defaultRule,
                                                     superviseResponse: superviseResponse)
        if AssistantModelChoice.routeSupervisionIneligible(supervisionRequired: supervisionRequired,
                                                           route: route, effective: current) {
            return false
        }
        let sentModel = model?.emptyAsNil
        let resolvedModel = sentModel.flatMap { id in route.models.first { $0.id.lowercased() == id.lowercased() } }
        let sanitizedEffort = AssistantModelChoice.resolvedEffort(
            currentEffort: current.effort,
            currentEngine: currentEngine(session: session, effective: current),
            targetEngine: route.runtime,
            targetModel: resolvedModel,
            targetRuntimeEfforts: AssistantModelChoice.runtimeEfforts(catalog: executionCatalog, runtime: route.runtime)
        )
        let pick = ModelPick(launcher: "", model: sentModel, effort: sanitizedEffort,
                             runtime: route.runtime, channel: route.channel)
        if let session, AssistantModelChoice.specSwitchNeeded(session: session, pick: pick, target: nil, targetEngine: route.runtime) {
            if canSwitch { return offerSwitch(pick, to: route.title) }
            if AssistantModelChoice.isOtherEngine(
                sessionAgent: AssistantModelChoice.sessionEngine(session),
                launcherAgent: route.runtime
            ) {
                return false
            }
        }
        if AssistantModelChoice.isCurrentRoute(route, effective: current),
           (current.model?.emptyAsNil ?? "") == (sentModel ?? ""),
           (current.effort?.emptyAsNil ?? "") == (sanitizedEffort ?? "") {
            return true
        }
        busyLauncher = route.id
        defer { busyLauncher = nil }
        return await keep(pick, switchTarget: pick, destination: route.title)
    }

    /// Sends an in-place pick. The hub alone knows when a pick needs a handoff instead (for example a same-engine pick
    /// that would leave a managed private profile): it refuses with `explicit_switch_required`, keeps nothing, and the
    /// panel then offers the same switch confirmation a cross-engine pick gets, rather than an error.
    private func keep(_ pick: ModelPick, switchTarget: ModelPick, destination: String) async -> Bool {
        let allowsHandoff = canSwitch
        switch await deps.keep(key, pick, allowsHandoff) {
        case .saved: return true
        case .failed: return false
        case .handoffRequired:
            guard allowsHandoff, isCurrent, !switching, !switchUncertain, switchPick == nil else { return false }
            return offerSwitch(switchTarget, to: destination)
        }
    }

    /// Stages `pick` for the switch confirmation; returns false because no model pick was kept.
    private func offerSwitch(_ pick: ModelPick, to destination: String) -> Bool {
        switchPick = pick
        switchDestination = destination
        switchConfirmationPresented = true
        return false
    }

    func cancelSwitch() {
        guard !switching, !switchUncertain else { return }
        clearSwitchSelection()
        switchError = nil
    }

    private func clearSwitchSelection() {
        switchConfirmationPresented = false
        switchPick = nil
        switchDestination = ""
        preparedSwitch = nil
        switchUncertain = false
        switchCheckOnly = false
    }

    enum SwitchSave: Equatable { case pending, applied }

    /// A switch the server took: it answers at once and moves the conversation behind the answer.
    struct AcceptedSwitch: Equatable {
        let operationID: String
        let source: SessionKey
        let destination: String
    }
    /// The latest switch that was saved as `.pending`.
    @ObservationIgnored private(set) var acceptedSwitch: AcceptedSwitch?
    /// Reads how far a switch is, without the panel: what follows it outlives the sheet.
    var switchStatus: (SessionKey, String) async throws -> APIClient.ConversationSwitchReceipt { deps.switchStatus }

    /// Claim the tap synchronously. The system dismisses the dialog independently of this operation.
    func confirmSwitch(session: Session?) -> Task<SwitchSave?, Never>? {
        guard isCurrent, session?.unlisted != true, let pick = switchPick, busyLauncher == nil else { return nil }
        if AgyAccountChoice.matches(pick.launcher) {
            guard session?.executionMachineRef == machine,
                  switchUncertain || agyProfiles.accounts.canSelect(pick.launcher, excluding: nil) else { return nil }
        }
        switchConfirmationPresented = false
        switching = true
        busyLauncher = pick.launcher.emptyAsNil ?? pick.channel ?? pick.runtime ?? ""
        retainForSwitch?(true)
        switchError = nil
        return Task { await submitSwitch(pick, session: session) }
    }

    private func submitSwitch(_ pick: ModelPick, session: Session?) async -> SwitchSave? {
        let retryingUnconfirmed = switchUncertain
        var submitted = false
        defer {
            switching = false
            busyLauncher = nil
            retainForSwitch?(switchUncertain)
        }
        do {
            if preparedSwitch == nil {
                guard let session else { throw Self.switchUnavailable }
                let state = try await deps.segments(key)
                guard isCurrent, state.enabled, state.epoch >= 1 else { throw Self.switchUnavailable }
                if state.supervisionRequired == true {
                    if !pick.launcher.isEmpty {
                        let latest = try await deps.launchers(machine, true)
                        guard isCurrent else { return nil }
                        guard let target = latest.launchers.first(where: { $0.name == pick.launcher }),
                              AssistantModelChoice.launcherSupervisionPolicy(target) else {
                            throw APIError(status: 409, message: String(localized: "This connection cannot receive separate task follow-up instructions."))
                        }
                    } else if !AssistantModelChoice.routeSupervisionPolicy(pick.runtime) {
                        throw APIError(status: 409, message: String(localized: "This connection cannot receive separate task follow-up instructions."))
                    }
                }
                preparedSwitch = APIClient.ConversationSwitchRequest(
                    operationID: UUID().uuidString.lowercased(), expectedEpoch: state.epoch,
                    sourceMachineID: session.machineID, machineID: session.effectiveMachineID,
                    launcher: pick.launcher, model: pick.model, effort: pick.effort,
                    permissionMode: session.permissionMode,
                    runtime: pick.runtime, channel: pick.channel)
            }
            guard isCurrent, let request = preparedSwitch else { return nil }
            if switchCheckOnly { return await checkAcceptedSwitch(request) }
            if retryingUnconfirmed, case .resolved(let result) = await reconcileSwitch(request) {
                return result
            }
            guard isCurrent else { return nil }
            submitted = true
            let receipt = try await deps.switchConversation(key, request)
            return await applySwitchReceipt(receipt, request: request)
        } catch {
            guard isCurrent else { return nil }
            let apiError = error as? APIError
            let delivery = apiError?.fields["delivered"]
            let refused = delivery == "none"
                || (delivery == nil && (apiError?.status).map { [400, 401, 403, 404].contains($0) } == true)
            // The epoch can advance after the first read and before the replay reaches the hub.
            if retryingUnconfirmed, submitted, let request = preparedSwitch,
               case .resolved(let result) = await reconcileSwitch(request) {
                return result
            }
            guard isCurrent else { return nil }
            // A refusal of a replay does not tell us whether the previous attempt landed.
            let problem = error.shown ?? error.localizedDescription
            if retryingUnconfirmed || (submitted && !refused) {
                switchUncertain = true
                switchError = String(localized: "The switch result is unconfirmed. Retrying uses the same request; it will not start another switch. \(problem)")
            } else {
                clearSwitchSelection()
                switchError = problem
                if submitted { await deps.refreshAssistant(key) }
            }
            return nil
        }
    }

    private static var switchUnavailable: APIError {
        APIError(status: 409, message: String(localized: "Switching connections is unavailable. Refresh the conversation and try again."))
    }

    private enum SwitchReconciliation {
        case unresolved
        case resolved(SwitchSave?)
    }

    private func sourceKey(for request: APIClient.ConversationSwitchRequest) -> SessionKey {
        var source = key
        source.machineID = request.sourceMachineID
        return source
    }

    private func reconcileSwitch(_ request: APIClient.ConversationSwitchRequest) async -> SwitchReconciliation {
        let source = sourceKey(for: request)
        // A 404 read before the epoch advances could race a late insert of the original request.
        let state = try? await deps.segments(source)
        guard isCurrent else { return .resolved(nil) }
        do {
            let receipt = try await deps.switchStatus(source, request.operationID)
            guard matches(receipt, request: request) else { return .unresolved }
            // A rejected operation is terminal even if current state is temporarily unavailable.
            // Require a new selection and confirmation, including when another device has changed the epoch.
            if receipt.phase == "rejected", let state, state.enabled, state.epoch > request.expectedEpoch {
                await finishSwitchWithIssue(String(localized: "This conversation changed. Choose a connection again."))
                return .resolved(nil)
            }
            return .resolved(await applySwitchReceipt(receipt, request: request))
        } catch let error as APIError where error.status == 404 {
            guard let state, state.enabled, state.epoch > request.expectedEpoch,
                  state.activeSwitch?.operationID != request.operationID else { return .unresolved }
            await finishSwitchWithIssue(String(localized: "This conversation changed. Choose a connection again."))
            return .resolved(nil)
        } catch {
            return .unresolved
        }
    }

    private func finishSwitchWithIssue(_ message: String) async {
        guard isCurrent else { return }
        clearSwitchSelection()
        switchError = message
        await deps.refreshAssistant(key)
    }

    private func matches(_ receipt: APIClient.ConversationSwitchReceipt,
                         request: APIClient.ConversationSwitchRequest) -> Bool {
        receipt.operationID == request.operationID
            && (receipt.expectedEpoch == nil || receipt.expectedEpoch == request.expectedEpoch)
    }

    private func checkAcceptedSwitch(_ request: APIClient.ConversationSwitchRequest) async -> SwitchSave? {
        // An accepted receipt establishes the outcome of this operation, not the current connection.
        switchUncertain = true
        switchCheckOnly = true
        guard let state = try? await deps.segments(sourceKey(for: request)), isCurrent, state.enabled,
              state.epoch > request.expectedEpoch else {
            switchError = String(localized: "The switch was accepted. Check which connection is now in use.")
            return nil
        }
        if state.epoch - request.expectedEpoch > 1
            || (state.activeSwitch.map { $0.operationID != request.operationID } ?? false) {
            await finishSwitchWithIssue(String(localized: "This conversation changed. Choose a connection again."))
            return nil
        }
        return await finishSavedSwitch(.applied)
    }

    private func applySwitchReceipt(_ receipt: APIClient.ConversationSwitchReceipt,
                                    request: APIClient.ConversationSwitchRequest) async -> SwitchSave? {
        guard isCurrent else { return nil }
        switch (matches(receipt, request: request) ? receipt.phase : "") {
        case "preparing", "prepared", "active":
            acceptedSwitch = AcceptedSwitch(operationID: request.operationID, source: sourceKey(for: request),
                                            destination: switchDestination)
            return await finishSavedSwitch(.pending)
        case "accepted": return await checkAcceptedSwitch(request)
        case "rejected":
            await finishSwitchWithIssue(String(localized: "The connection switch was rejected."))
            return nil
        default:
            switchUncertain = true
            switchError = String(localized: "The switch result is unconfirmed. Retry to check the same request.")
            return nil
        }
    }

    private func finishSavedSwitch(_ saved: SwitchSave) async -> SwitchSave? {
        await deps.refreshAssistant(key)
        guard isCurrent else { return nil }
        clearSwitchSelection()
        Haptics.success()
        return saved
    }

    /// Pins or unpins the conversation's own model pick (`assistant_model_pick_pin`).
    func setPinned(_ pinned: Bool) async -> Bool {
        guard isCurrent, canPin, !pinBusy, busyLauncher == nil, !switchUncertain else { return false }
        pinBusy = true
        defer { pinBusy = false }
        return await deps.pin(key, pinned)
    }

    /// The reachable default launcher this conversation can follow directly when no saved pick exists.
    func reachableDefaultLauncher(session: Session?, effective: AssistantModelChoice.Effective) -> Launcher? {
        AssistantModelChoice.reachableDefaultLauncher(
            session: session,
            effective: effective,
            response: response,
            rule: defaultRule,
            superviseResponse: superviseResponse,
            canSwitch: canSwitch,
            supervisionRequired: supervisionRequired
        )
    }

    /// Follows the configured default launcher directly (via switch confirmation or pick) when no saved pick exists.
    func followDefault(session: Session?) async -> Bool {
        guard isCurrent, busyLauncher == nil, !pinBusy, !switchUncertain else { return false }
        let current = AssistantModelChoice.effective(session: session, response: response, rule: defaultRule,
                                                     superviseResponse: superviseResponse)
        if current.picked { return await followDefault() }
        canSwitch = deps.canSwitch(key)
        guard let target = reachableDefaultLauncher(session: session, effective: current) else { return false }
        return await choose(launcher: target.name, model: nil, session: session)
    }

    /// The conversation follows its default model rule again.
    func followDefault() async -> Bool {
        guard isCurrent, busyLauncher == nil, !pinBusy, !switchUncertain else { return false }
        cancelSwitch()
        busyLauncher = ""
        defer { busyLauncher = nil }
        return await deps.drop(key)
    }
}

/// One HubLink owns this cache. Open sheets share their panel; only in-flight and unverified switches
/// keep it alive after both entry points close.
final class AssistantModelPanelStore {
    private final class Entry {
        weak var panel: AssistantModelPanelModel?
        var pending: AssistantModelPanelModel?
    }

    private var entries: [SessionKey: Entry] = [:]

    func panel(for key: SessionKey, machine: MachineRef? = nil, make: () -> AssistantModelPanelModel) -> AssistantModelPanelModel {
        entries = entries.filter { $0.value.panel != nil }
        if let panel = entries[key]?.panel, machine == nil || panel.machine == machine {
            return panel
        }
        let panel = make()
        let entry = Entry()
        entry.panel = panel
        entries[key] = entry
        panel.retainForSwitch = { [weak entry, weak panel] retain in
            entry?.pending = retain ? panel : nil
        }
        return panel
    }
}

extension AppModel {
    func assistantModelPanel(key: SessionKey, machine: MachineRef,
                             defaultRule: AssistantModelChoice.DefaultRule) -> AssistantModelPanelModel {
        guard let hubLink = link(key.group) else {
            return AssistantModelPanelModel(key: key, machine: machine, defaultRule: defaultRule, isCurrent: { false })
        }
        let store = hubLink.assistantModelPanels
        return store.panel(for: key, machine: machine) {
            let isCurrent: @MainActor @Sendable () -> Bool = { [weak self, weak hubLink, weak store] in
                guard let self, let hubLink, let store else { return false }
                return self.link(key.group) === hubLink && hubLink.assistantModelPanels === store
                    && (self.session(key)?.executionMachineRef ?? machine) == machine
            }
            return AssistantModelPanelModel(key: key, machine: machine, defaultRule: defaultRule, isCurrent: isCurrent)
        }
    }
}

/// The sheet opened from an Assistant composer's model button (#6542): every launcher the assistant can use on its
/// machine, each one's models, the ones that can't run here with the hub's reason, and the way back to the default.
/// A pick is kept for this conversation only (#5033) and holds from the next message.
struct AssistantModelSheet: View {
    @Environment(AppModel.self) private var model
    let session: Session?
    var panel: AssistantModelPanelModel
    var exhaustedAccount: AgyAccountChoice? = nil
    @Environment(\.dismiss) private var dismiss
    @State private var typingTarget: TypingTarget?
    @State private var choosingAccount = false
    @State private var selectedAccount: AgyAccountChoice?

    private var launchers: [Launcher] { panel.response?.launchers ?? [] }

    private var excludedLauncher: String? {
        exhaustedAccount?.machine == panel.machine ? exhaustedAccount?.launcher : nil
    }

    private var effective: AssistantModelChoice.Effective {
        AssistantModelChoice.effective(session: session, response: panel.response, rule: panel.defaultRule,
                                       superviseResponse: panel.superviseResponse)
    }

    private var backTitle: String {
        String(localized: panel.defaultRule == .own ? "Undo pick" : "Follow default")
    }

    private var backFooter: String {
        switch panel.defaultRule {
        case .own:
            String(localized: "This conversation has its own model. Undoing the pick makes its next messages use the setup it started with again.")
        case .supervise:
            String(localized: "This conversation has its own model. Following the default makes its next messages use Model configuration › Background supervisor again.")
        case .assistant:
            String(localized: "This conversation has its own model. Following the default makes its next messages use Model configuration › Assistant again.")
        case .main:
            String(localized: "This conversation has its own model. Following the default makes its next messages use Model configuration › Main chat again.")
        }
    }

    private var missingRecovery: String {
        switch panel.defaultRule {
        case .own:
            String(localized: "This conversation's launcher is no longer available. Undo the pick or choose another launcher.")
        case .supervise:
            String(localized: "This conversation's launcher is no longer available. Follow the Background supervisor default or choose another launcher.")
        case .assistant:
            String(localized: "This conversation's launcher is no longer available. Follow the Assistant default or choose another launcher.")
        case .main:
            String(localized: "This conversation's launcher is no longer available. Follow the Main Chat default or choose another launcher.")
        }
    }

    var body: some View {
        @Bindable var panel = panel
        NavigationStack {
            List {
                if let problem = panel.loadError {
                    Section {
                        Label(problem, systemImage: Theme.Icon.error)
                            .font(Theme.Font.secondary).foregroundStyle(Theme.cautionText)
                        Button { Task { await panel.load(refresh: true) } } label: {
                            Label(String(localized: "Retry"), systemImage: Theme.Icon.error)
                        }
                    }
                }
                if effective.picked {
                    Section {
                        if panel.canPin {
                            Toggle(isOn: Binding(
                                get: { session?.modelPick?.isPinned == true },
                                set: { next in Task { _ = await panel.setPinned(next) } }
                            )) {
                                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                    Text("Keep this model when switching all models")
                                        .font(Theme.Font.body)
                                    Text("Switch all models leaves this conversation on this model, even when it makes the others follow the defaults.")
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.secondary)
                                }
                            }
                            .disabled(panel.pinBusy || panel.busyLauncher != nil || panel.switchUncertain)
                            .accessibilityIdentifier("assistantModel.pin")
                        }
                        Button(role: .destructive) {
                            Task {
                                if await panel.followDefault() { dismiss() }
                            }
                        } label: {
                            Label(backTitle, systemImage: Theme.Icon.clearContext)
                                .lineLimit(1)
                        }
                        .disabled(panel.busyLauncher != nil || panel.pinBusy || panel.switchUncertain)
                    } footer: {
                        Text(backFooter)
                    }
                }
                if panel.isMissing(effective) {
                    Section {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(effective.launcher.emptyAsNil ?? effective.providerID).font(Theme.Font.heading).foregroundStyle(.secondary)
                            if let model = effective.model {
                                Text(SessionModes.modelName(model) ?? model)
                                    .font(Theme.Font.label).foregroundStyle(.secondary)
                            }
                            Text(missingRecovery)
                                .font(Theme.Font.label).foregroundStyle(.secondary)
                        }
                        .accessibilityIdentifier("assistantModel.missing.\(effective.providerID)")
                        if panel.reachableDefaultLauncher(session: session, effective: effective) != nil {
                            Button(action: recover) {
                                Label(backTitle, systemImage: Theme.Icon.clearContext)
                                    .lineLimit(1)
                            }
                            .disabled(panel.busyLauncher != nil || panel.pinBusy || panel.switchUncertain)
                            .accessibilityIdentifier("assistantModel.missing.followDefault")
                        }
                    }
                }
                ForEach(panel.products) { launcher in
                    if AgyAccountChoice.matches(launcher.name) {
                        Button {
                            selectedAccount = nil
                            choosingAccount = true
                        } label: {
                            AgyProductRow(profiles: panel.agyProfiles, selected: effective.launcher)
                        }
                        .disabled(panel.busyLauncher != nil || panel.switchUncertain)
                        .accessibilityIdentifier("assistantModel.agy")
                    } else {
                        section(launcher)
                    }
                }
                ForEach(panel.executionRoutes) { route in
                    routeSection(route)
                }
                if !panel.unavailable.isEmpty {
                    Section(String(localized: "Unavailable here")) {
                        ForEach(panel.unavailable) { item in
                            UnavailableLauncherRow(item: item)
                                .accessibilityIdentifier("assistantModel.unavailable.\(item.name)")
                        }
                    }
                }
            }
            .themedPage()
            .navigationTitle(String(localized: "Model [Assistant View c98e11]"))
            #if os(iOS) || os(visionOS)
            .navigationBarTitleDisplayMode(.inline)
            #endif
            .toolbar {
                SheetClose(disabled: panel.switching) { dismiss() }
            }
            .refreshable { await panel.load(refresh: true) }
            .navigationDestination(isPresented: $choosingAccount) { accountDestination }
            .sheet(item: $typingTarget) { target in
                switch target {
                case .launcher(let name):
                    TypedModelSheet(machine: panel.machine, launcher: name, purpose: "assistant",
                                    note: String(localized: "Used for this conversation's next messages, on every device.")) { id in
                        chooseModel(launcher: name, modelID: id)
                    }
                case .route(let route):
                    TypedModelSheet(note: String(localized: "Used for this conversation's next messages, on every device.")) { id in
                        Task {
                            if await panel.chooseRoute(route, model: id, session: session) { dismiss() }
                        }
                    }
                }
            }
        }
        .safeAreaInset(edge: .top, spacing: Theme.Space.flush) { switchFeedback }
        .task(id: model.launchersRevision) {
            await panel.load(refresh: panel.response != nil)
        }
        .task(id: panel.agyProfiles.hasLaunchers) {
            if panel.agyProfiles.hasLaunchers {
                await panel.agyProfiles.load(model)
            }
        }
        .onAppear {
            if excludedLauncher != nil { choosingAccount = true }
        }
        .onChange(of: session?.executionMachineRef, initial: true) { _, machine in
            if let machine, machine != panel.machine {
                selectedAccount = nil
                panel.cancelSwitch()
                dismiss()
            }
        }
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
        .interactiveDismissDisabled(panel.switching)
        .onChange(of: panel.isCurrent) { _, current in
            if !current { dismiss() }
        }
        .accessibleConfirmationDialog("Switch this conversation?", isPresented: $panel.switchConfirmationPresented,
                                      titleVisibility: .visible, hasCancel: true) {
            Button(action: confirmSwitch) { Text("Switch connection").lineLimit(1) }
                .accessibilityIdentifier("assistantModel.switch.confirm")
            Button("Cancel", role: .cancel) {
                panel.cancelSwitch()
            }
            .lineLimit(1)
            .accessibilityIdentifier("assistantModel.switch.cancel")
        } message: {
            Text("Continue with \(panel.switchDestination) using recent messages and a summary. The conversation and its tasks stay here. Some details may be summarized. The new connection will take over with your next message.")
                .accessibilityIdentifier("assistantModel.switch.message")
        }
    }

    @ViewBuilder private var accountDestination: some View {
        if let target = selectedAccount?.selected(on: panel.machine, in: launchers),
           panel.agyProfiles.accounts.canSelect(target.name, excluding: excludedLauncher) {
            List {
                Button("Choose an account") { selectedAccount = nil }.lineLimit(1)
                section(target)
            }
            .themedPage()
            .navigationTitle("Antigravity")
            .refreshable { await panel.load(refresh: true) }
        } else {
            AgyAccountPicker(profiles: panel.agyProfiles,
                             selected: excludedLauncher ?? effective.launcher, excluding: excludedLauncher) { choice in
                guard panel.isCurrent, choice.machine == panel.machine else { return }
                selectedAccount = choice
            }
        }
    }

    @ViewBuilder private var switchFeedback: some View {
        if panel.switching || panel.switchError != nil {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if panel.switching {
                    ProgressView {
                        if panel.switchUncertain { Text("Checking the connection switch…") }
                        else { Text("Saving connection switch…") }
                    }
                    .accessibilityIdentifier("assistantModel.switch.saving")
                } else if let problem = panel.switchError {
                    Label(problem, systemImage: Theme.Icon.error)
                        .font(Theme.Font.secondary).foregroundStyle(Theme.cautionText)
                        .accessibilityIdentifier("assistantModel.switch.error")
                    if panel.switchPick != nil {
                        Button(action: confirmSwitch) {
                            if panel.switchCheckOnly { Text("Check switch status") }
                            else { Text("Retry") }
                        }
                            .lineLimit(1)
                            .accessibilityIdentifier("assistantModel.switch.retry")
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(Theme.Space.m)
            .background(.regularMaterial)
        }
    }

    private func recover() {
        Haptics.tap()
        Task {
            if await panel.followDefault(session: session) { dismiss() }
        }
    }

    private func confirmSwitch() {
        guard let operation = panel.confirmSwitch(session: session) else { return }
        Task {
            guard let saved = await operation.value, panel.isCurrent else { return }
            switch saved {
            case .pending:
                if let accepted = panel.acceptedSwitch { announce(accepted) }
            case .applied:
                model.toast = Toast(String(localized: "Connection switched."), style: .success)
            }
            dismiss()
        }
    }

    /// Says that the conversation is moving, then how that ended. The sheet is gone by then, so neither it nor its panel is
    /// held. The toasts do not name the conversation, so an end is told only on its screen; the server writes a notice into
    /// the conversation when a switch is undone.
    private func announce(_ accepted: AssistantModelPanelModel.AcceptedSwitch) {
        model.toast = Toast(String(localized: "Switching to \(accepted.destination). You can send messages now."),
                            duration: .seconds(10))
        let key = panel.key, status = panel.switchStatus
        Task { [model] in
            await SwitchFollower.follow(accepted, status: status) { end in
                guard model.visibleSession == key else { return }
                switch end {
                case .switched:
                    model.toast = Toast(String(localized: "Switched to \(accepted.destination)"), style: .success)
                case .undone:
                    model.toast = Toast(String(localized: "The switch didn't work. This chat still uses its earlier connection. You can try again."), style: .error)
                }
            }
        }
    }

    @ViewBuilder
    private func section(_ launcher: Launcher) -> some View {
        let list = panel.list(launcher.name)
        let locked = list?.locked
        let models = panel.models(launcher.name)
        let configured = AssistantModelChoice.configuredFallback(launcher, models: models, locked: locked)
        let selected = AssistantModelChoice.selectedModel(
            effective, launcher: launcher.name, aliases: panel.selectionAliases(launcher.name), configuredModel: configured?.id)
        let targetAgent = AssistantModelChoice.launcherEngine(launcher)
        let otherEngine = !panel.canSwitch
            && session?.launcher != launcher.name
            && ((AgyAccountChoice.matches(launcher.name) && session.map { AssistantModelChoice.switchNeeded(session: $0, target: launcher) } == true)
                || AssistantModelChoice.isOtherEngine(
                sessionAgent: AssistantModelChoice.sessionEngine(session),
                launcherAgent: targetAgent
            ))
        let supervisionBlocked = AssistantModelChoice.supervisionIneligible(
            supervisionRequired: panel.supervisionRequired,
            launcher: launcher,
            effective: effective
        )
        Section {
            if otherEngine {
                let from = session?.agentLabelHint?.emptyAsNil
                    ?? AssistantModelChoice.otherEngineName(AssistantModelChoice.sessionEngine(session))
                let to = AssistantModelChoice.otherEngineName(targetAgent)
                Label(String(localized: "Switching from \(from) to \(to) needs a new conversation"),
                      systemImage: Theme.Icon.locked)
                    .font(Theme.Font.secondary).foregroundStyle(.secondary)
                    .accessibilityIdentifier("assistantModel.otherEngine.\(launcher.name)")
            } else if supervisionBlocked {
                Label(String(localized: "This connection cannot receive separate task follow-up instructions."),
                      systemImage: Theme.Icon.locked)
                    .font(Theme.Font.secondary).foregroundStyle(.secondary)
                    .accessibilityIdentifier("assistantModel.supervisionUnavailable.\(launcher.name)")
            } else {
                // A real Default row comes from the catalog. Synthesize one for the active setup or for a runtime
                // launcher whose loaded catalog is empty with no configured model (#31512).
                if AssistantModelChoice.showsDefaultRow(
                    launcher,
                    models: models,
                    configured: configured,
                    listLoaded: list != nil,
                    selected: selected
                ) {
                    row(launcher: launcher.name, modelID: "", title: String(localized: "Default [Prompt Composer 844b8c]"),
                        detail: launcher.model == "默认" ? nil : launcher.model, ticked: selected == "", locked: nil) // i18n-ignore: legacy wire value, never displayed
                }
                if let locked {
                    Label(locked, systemImage: Theme.Icon.locked)
                        .font(Theme.Font.secondary).foregroundStyle(.secondary)
                        .accessibilityIdentifier("assistantModel.locked.\(launcher.name)")
                }
                if let problem = panel.error(launcher.name), list != nil {
                    HStack(spacing: Theme.Space.s) {
                        Label(problem, systemImage: Theme.Icon.error)
                            .font(Theme.Font.secondary).foregroundStyle(Theme.cautionText)
                        Spacer(minLength: Theme.Space.s)
                        Button(String(localized: "Retry")) { Task { await panel.load(refresh: true) } }
                            .lineLimit(1)
                    }
                }
                if let list {
                    if let configured {
                        // No catalog (a direct API or an older node): its configured model is still a concrete choice.
                        // A locked launcher sends Default (nil), never an overriding concrete model ID.
                        row(launcher: launcher.name, modelID: configured.sendsDefault ? "" : configured.id,
                            title: SessionModes.modelName(configured.id) ?? configured.id,
                            detail: nil, ticked: selected == configured.id || (configured.sendsDefault && selected == ""), locked: nil)
                    } else {
                        ForEach(models) { m in
                            row(launcher: launcher.name, modelID: m.isDefault ? "" : m.id,
                                title: m.displayName, detail: m.detail,
                                ticked: selected == (m.isDefault ? "" : m.id), locked: nil, custom: m.custom)
                        }
                    }
                    if list.takesTypedModel, model.offersTypedModels(panel.key.group) {
                        Button { typingTarget = .launcher(launcher.name) } label: {
                            Label(String(localized: "Other Model…"), systemImage: Theme.Icon.keyboard).lineLimit(1)
                        }
                        .disabled(panel.busyLauncher != nil || panel.switchUncertain)
                        .accessibilityIdentifier("assistantModel.other.\(launcher.name)")
                    }
                } else if panel.error(launcher.name) != nil {
                    Button { Task { await panel.load(refresh: true) } } label: {
                        Label(String(localized: "Retry"), systemImage: Theme.Icon.error).lineLimit(1)
                    }
                } else {
                    HStack(spacing: Theme.Space.s) {
                        ProgressView().controlSize(.small)
                        Text(String(localized: "Reading models…")).font(Theme.Font.secondary).foregroundStyle(.secondary)
                    }
                }
            }
        } header: {
            Text(launcher.title)
        }
    }

    @ViewBuilder
    private func routeSection(_ route: AssistantModelChoice.ExecutionRoute) -> some View {
        let selected = AssistantModelChoice.selectedRouteModel(effective, route: route)
        let otherEngine = !panel.canSwitch
            && !AssistantModelChoice.isCurrentRoute(route, effective: effective)
            && AssistantModelChoice.isOtherEngine(
                sessionAgent: AssistantModelChoice.sessionEngine(session),
                launcherAgent: route.runtime
            )
        let supervisionBlocked = AssistantModelChoice.routeSupervisionIneligible(
            supervisionRequired: panel.supervisionRequired,
            route: route,
            effective: effective
        )
        Section {
            if otherEngine {
                let from = session?.agentLabelHint?.emptyAsNil
                    ?? AssistantModelChoice.otherEngineName(AssistantModelChoice.sessionEngine(session))
                let to = AssistantModelChoice.otherEngineName(route.runtime)
                Label(String(localized: "Switching from \(from) to \(to) needs a new conversation"),
                      systemImage: Theme.Icon.locked)
                    .font(Theme.Font.secondary).foregroundStyle(.secondary)
                    .accessibilityIdentifier("assistantModel.otherEngine.\(route.id)")
            } else if supervisionBlocked {
                Label(String(localized: "This connection cannot receive separate task follow-up instructions."),
                      systemImage: Theme.Icon.locked)
                    .font(Theme.Font.secondary).foregroundStyle(.secondary)
                    .accessibilityIdentifier("assistantModel.supervisionUnavailable.\(route.id)")
            } else {
                ForEach(route.models) { m in
                    routeRow(route: route, modelID: m.id, title: m.displayName, detail: m.detail,
                             ticked: selected == m.id)
                }
                if model.offersTypedModels(panel.key.group) {
                    Button { typingTarget = .route(route) } label: {
                        Label(String(localized: "Other Model…"), systemImage: Theme.Icon.keyboard).lineLimit(1)
                    }
                    .disabled(panel.busyLauncher != nil || panel.switchUncertain)
                    .accessibilityIdentifier("assistantModel.other.\(route.id)")
                }
            }
        } header: {
            Text(route.title)
        }
    }

    private func routeRow(route: AssistantModelChoice.ExecutionRoute, modelID: String, title: String,
                          detail: String?, ticked: Bool) -> some View {
        let second = launcherModelRowDetail(owner: route.channel, detail: detail)
        return Button {
            Haptics.tap()
            Task {
                if await panel.chooseRoute(route, model: modelID.isEmpty ? nil : modelID, session: session) {
                    dismiss()
                }
            }
        } label: {
            HStack(spacing: Theme.Space.m) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title).font(Theme.Font.heading).foregroundStyle(.primary).lineLimit(1)
                    if let second {
                        Text(second).font(Theme.Font.label.monospaced()).foregroundStyle(.secondary).lineLimit(1)
                    }
                }
                Spacer(minLength: Theme.Space.s)
                if ticked { ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent).fontWeight(.semibold) }
            }
            .contentShape(.rect)
        }
        .disabled(panel.busyLauncher != nil || panel.switchUncertain)
        .accessibilityIdentifier("assistantModel.\(route.id).\(modelID.isEmpty ? "default" : modelID)")
    }

    private func chooseModel(launcher: String, modelID: String) {
        Task {
            if AgyAccountChoice.matches(launcher),
               !panel.acceptsAccount(selectedAccount, launcher: launcher, excluding: excludedLauncher) { return }
            if await panel.choose(launcher: launcher, model: modelID.emptyAsNil, session: session) { dismiss() }
        }
    }

    private func row(launcher: String, modelID: String, title: String, detail: String?, ticked: Bool,
                     locked: String?, custom: Bool = false) -> some View {
        let second = launcherModelRowDetail(owner: launcher, detail: detail)
        return Button {
            Haptics.tap()
            chooseModel(launcher: launcher, modelID: modelID)
        } label: {
            HStack(spacing: Theme.Space.m) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title).font(custom ? Theme.Font.heading.monospaced() : Theme.Font.heading)
                        .foregroundStyle(.primary).lineLimit(1)
                    if let second {
                        Text(second).font(Theme.Font.label.monospaced()).foregroundStyle(.secondary).lineLimit(1)
                    }
                }
                Spacer(minLength: Theme.Space.s)
                if ticked { ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent).fontWeight(.semibold) }
            }
            .contentShape(.rect)
        }
        .disabled(locked != nil || panel.busyLauncher != nil || panel.switchUncertain)
        .accessibilityIdentifier("assistantModel.\(launcher).\(modelID.isEmpty ? "default" : modelID)")
    }

    private enum TypingTarget: Identifiable {
        case launcher(String)
        case route(AssistantModelChoice.ExecutionRoute)
        var id: String {
            switch self {
            case .launcher(let name): "launcher:\(name)"
            case .route(let route): route.id
            }
        }
    }
}
