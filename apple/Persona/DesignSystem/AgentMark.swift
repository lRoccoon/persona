import SwiftUI

/// Which agent runs in a session, as its mark draws it (#6390, the web's `AgentMark`): Claude's, Codex's (OpenAI's),
/// TRAE's own mark, else the first letter of the agent's name on a tile; and the client it runs in, from the node's
/// `agent_surface`. Shared single source of truth for brand, product name, and monogram resolution across
/// `AgentMark`, `CodingAgentAvatar`, and `HostingEngine`.
nonisolated struct AgentKind: Equatable, Sendable {
    /// The mark's image in the asset catalog (`Theme.Brand`), nil for an agent with no mark of its own.
    var brand: String?
    /// The agent's name: the mark's accessible name and the source of the letter tile.
    var name: String
    var surface: Surface?

    enum Surface: String, Sendable {
        /// Claude's or Codex's desktop app.
        case desktop
        /// Its command line, in a terminal: the mark carries </>.
        case cli
    }

    init(brand: String?, name: String, surface: Surface?) {
        self.brand = brand
        self.name = name
        self.surface = surface
    }

    init(descriptor: DriverDescriptorWire, surface: Surface? = nil) {
        let resolved = Self.resolveDescriptor(descriptor, agent: descriptor.family?.rawValue)
        self.surface = surface
        self.brand = resolved.brand
        self.name = resolved.name
    }

    init(launcher: Launcher) {
        surface = launcher.startsInDesktopApp ? .desktop : nil
        name = launcher.title
        if let descriptor = launcher.driver {
            let resolved = Self.resolveDescriptor(descriptor, agent: launcher.runtimeAgent, fallbackName: launcher.title)
            brand = resolved.brand
                ?? (descriptor.icon == nil && resolved.driver.isKnownFamily ? Self.brand(named: launcher.runtimeAgent) ?? Self.brand(named: launcher.name) : nil)
        } else {
            brand = launcher.resolvedDriver.brandAsset
                ?? Self.firstBrand(in: [launcher.runtimeAgent, launcher.displayName, launcher.name])
        }
    }

    init(_ s: Session) {
        surface = s.agentSurface.flatMap(Surface.init(rawValue:))
        let lower = (s.agent ?? "").lowercased()
        let resolved = Self.resolveFamilyAndBrand(
            family: s.resolvedFamily, rawAgentLower: lower, fallbackName: s.agentLabel,
            brandCandidates: [s.agent, s.agentLabelHint, Session.providerEngines.contains(lower) ? s.launcher : nil]
        )
        brand = resolved.brand
        name = resolved.name
    }

    init(_ harness: SubagentOverview.HarnessInfo) {
        surface = harness.agentSurface.flatMap(Surface.init(rawValue:))
        let lower = (harness.agent ?? "").lowercased()
        let family = resolveDriverFamily(agent: harness.agent, sourceKind: harness.sourceKind, defaultToClaudeWhenEmpty: true)
        let resolved = Self.resolveFamilyAndBrand(
            family: family, rawAgentLower: lower, fallbackName: harness.displayName,
            brandCandidates: [harness.agent, harness.agentLabel, harness.displayName,
                              Session.providerEngines.contains(lower) ? harness.launcher : nil]
        )
        brand = resolved.brand
        name = resolved.name
    }

    /// Shares and exports look up the displayed agent mark uniformly (no legacy letter override needed).
    static func prefersLetterMark(for session: Session?) -> Bool { false }

    /// The agent a token usage share names (`UsageAgentShare.agent`, #9984; spec/fixtures/agent-names); nil for "".
    init?(usageAgent agent: String) {
        let lower = agent.lowercased()
        guard !lower.isEmpty else { return nil }
        surface = nil
        if lower == "omp" {
            brand = nil; name = "Oh My Pi"
        } else if let resolvedBrand = Self.brand(named: lower) {
            brand = resolvedBrand; name = Self.canonicalProductName(forBrand: resolvedBrand, rawName: lower)
        } else {
            brand = nil; name = agent
        }
    }

    /// Resolves the brand asset from a driver descriptor's icon/family (nil for unknown drivers so they render a letter tile).
    static func brand(for descriptor: DriverDescriptorWire?) -> String? {
        descriptor.flatMap { resolveDriver(descriptor: $0, agent: $0.family?.rawValue).brandAsset }
    }

    /// The mark of an agent known by `name` ("TRAE", "TRAE CLI", "trae-cli"), ignoring case/punctuation; nil if unknown.
    static func brand(named name: String?) -> String? {
        DriverDescriptorBuiltins.brandAsset(forIconKey: name)
    }

    /// Single monogram extractor shared across `AgentKind`, `CodingAgentIdentity`, and `HostingEngine`.
    static func monogramLetter(for text: String) -> String {
        text.first(where: { $0.isLetter || $0.isNumber }).map { String($0).uppercased() } ?? "?"
    }

    /// Single canonical product-name table shared across `AgentKind(usageAgent:)` and `CodingAgentIdentity`.
    static func canonicalProductName(forBrand brand: String, rawName: String, explicitHint: String? = nil) -> String {
        if let hint = explicitHint?.trimmingCharacters(in: .whitespacesAndNewlines), !hint.isEmpty { return hint }
        switch brand {
        case Theme.Brand.claude: return "Claude Code"
        case Theme.Brand.openAI: return "Codex"
        case Theme.Brand.trae:
            return rawName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "trae" ? "TRAE" : Session.traeCLIName
        case Theme.Brand.agy:
            let key = rawName.lowercased().filter { !$0.isWhitespace && !".-_".contains($0) }
            return key == "antigravitydesktop" ? "Antigravity Desktop" : "Antigravity CLI"
        case Theme.Brand.cursor: return "Cursor"
        case Theme.Brand.gemini: return "Gemini CLI"
        case Theme.Brand.grok: return "Grok"
        case Theme.Brand.kimi: return "Kimi"
        case Theme.Brand.dsh: return "DSH"
        case Theme.Brand.copilot: return "GitHub Copilot"
        case Theme.Brand.opencode: return "opencode"
        case Theme.Brand.pi: return "pi"
        default: return rawName
        }
    }

    /// Unified descriptor identity resolution shared by `AgentKind` and `CodingAgentIdentity`.
    static func resolveDescriptor(_ descriptor: DriverDescriptorWire, agent: String?, fallbackName: String? = nil)
        -> (brand: String?, name: String, letter: String, driver: ResolvedDriver) {
        let driver = resolveDriver(descriptor: descriptor, agent: agent)
        let defaultName = fallbackName ?? (descriptor.family.flatMap { $0.rawValue.isEmpty ? nil : $0.rawValue } ?? "Agent")
        let name = fallbackName ?? driver.displayName ?? defaultName
        let glyph = driver.brand?.glyph?.trimmingCharacters(in: .whitespacesAndNewlines)
        return (driver.brandAsset, name, monogramLetter(for: (glyph?.isEmpty == false ? glyph : nil) ?? name), driver)
    }

    private static func firstBrand(in candidates: [String?]) -> String? {
        candidates.lazy.compactMap(brand(named:)).first
    }

    private static func resolveFamilyAndBrand(family: DriverFamily, rawAgentLower: String, fallbackName: String,
                                              brandCandidates: [String?]) -> (brand: String?, name: String) {
        let asset = DriverDescriptorBuiltins.brandAsset(for: family)
        let builtin = DriverDescriptorBuiltins.displayName(for: family)
        if family == .codex { return (asset ?? Theme.Brand.openAI, builtin ?? "Codex") }
        if rawAgentLower == "trae" { return (Theme.Brand.trae, "TRAE") }
        if family == .traex { return (asset ?? Theme.Brand.trae, builtin ?? Session.traeCLIName) }
        if family == .claude { return (asset ?? Theme.Brand.claude, builtin ?? "Claude Code") }
        return (asset ?? firstBrand(in: brandCandidates), fallbackName)
    }

    var letter: String { Self.monogramLetter(for: name) }

    /// "Claude Code, command line": the mark's accessible name.
    var spoken: String {
        switch surface {
        case .cli: String(localized: "\(name), command line", comment: "An agent's mark: the agent, run from its command line")
        case .desktop: String(localized: "\(name), desktop app", comment: "An agent's mark: the agent, run in its desktop app")
        case nil: name
        }
    }
}

/// Unified rendering primitive shared by `AgentMark`, `CodingAgentAvatar`, and `SessionAvatar`.
struct AgentAvatarSurface<CornerOverlay: View>: View {
    enum Content {
        case brand(asset: String?, letter: String, glyphSide: CGFloat, monochromeTint: Color,
                   letterFont: Font, showsTileBackground: Bool, clampDynamicType: Bool)
        case symbol(name: String, tint: Color)
    }

    enum Backdrop { case none, circle, squircle }

    struct StatusOverlay {
        var status: CodingAgentAvatar.Status
        var alignment: Alignment
        var ringColor: Color
        var ringPadding: CGFloat
        var offset: CGSize
        var decorative: Bool
    }

    var content: Content
    var side: CGFloat
    var scaledFrame = true
    var backdrop: Backdrop = .none
    var statusOverlay: StatusOverlay? = nil
    var accessibilityLabel: String? = nil
    var decorative = false
    var accessibilityID: String? = nil
    @ViewBuilder var cornerOverlay: () -> CornerOverlay

    var body: some View {
        sizedCore
            .overlay(alignment: statusOverlay?.alignment ?? .topTrailing) {
                if let overlay = statusOverlay {
                    StatusDot(state: overlay.status.state, size: overlay.status.size, waiting: overlay.status.waiting,
                              justFinished: overlay.status.justFinished, error: overlay.status.error)
                        .padding(overlay.ringPadding)
                        .background(overlay.ringColor, in: Circle())
                        .offset(x: overlay.offset.width, y: overlay.offset.height)
                        .accessibilityHidden(overlay.decorative)
                }
            }
            .overlay(alignment: .bottomTrailing) {
                cornerOverlay()
            }
    }

    @ViewBuilder private var sizedCore: some View {
        let base = Group {
            if scaledFrame { avatarCore.scaledFrame(width: side, height: side) }
            else { avatarCore.frame(width: side, height: side) }
        }
        if let accessibilityLabel {
            let labeled = base.accessibilityElement(children: .ignore).accessibilityLabel(accessibilityLabel).accessibilityHidden(decorative)
            if let accessibilityID { labeled.accessibilityIdentifier(accessibilityID) } else { labeled }
        } else {
            base
        }
    }

    private var avatarCore: some View {
        ZStack {
            switch backdrop {
            case .none: EmptyView()
            case .circle: Circle().fill(Theme.card).overlay(Circle().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline))
            case .squircle: RoundedRectangle(cornerRadius: side * 0.3, style: .continuous).fill(Theme.Fill.chip)
            }
            switch content {
            case .brand(let asset, let letter, let glyphSide, let tint, let font, let tileBg, let clampDT):
                if let asset {
                    BrandMark(asset, side: glyphSide).foregroundStyle(tint)
                } else {
                    let tile = Text(letter).font(font).minimumScaleFactor(0.5).lineLimit(1).foregroundStyle(.secondary)
                    Group { if clampDT { tile.dynamicTypeSize(...DynamicTypeSize.xLarge) } else { tile } }
                        .scaledFrame(width: glyphSide * 0.92, height: glyphSide * 0.92)
                        .background(tileBg ? Theme.Fill.chip : Color.clear,
                                    in: RoundedRectangle(cornerRadius: Theme.Radius.thumbnail, style: .continuous))
                }
            case .symbol(let name, let tint):
                ThemedIcon(name).font(.system(size: side * 0.42, weight: .medium)).foregroundStyle(tint)
            }
        }
    }
}

extension AgentAvatarSurface where CornerOverlay == EmptyView {
    init(
        content: Content,
        side: CGFloat,
        scaledFrame: Bool = true,
        backdrop: Backdrop = .none,
        statusOverlay: StatusOverlay? = nil,
        accessibilityLabel: String? = nil,
        decorative: Bool = false,
        accessibilityID: String? = nil
    ) {
        self.content = content
        self.side = side
        self.scaledFrame = scaledFrame
        self.backdrop = backdrop
        self.statusOverlay = statusOverlay
        self.accessibilityLabel = accessibilityLabel
        self.decorative = decorative
        self.accessibilityID = accessibilityID
        self.cornerOverlay = { EmptyView() }
    }
}

/// The mark of the agent in a session, in a square box of `side` points (scaled with the text size).
/// Thin wrapper over `AgentAvatarSurface`.
struct AgentMark: View {
    var kind: AgentKind
    var side: CGFloat = Theme.Size.markS

    init(_ session: Session, side: CGFloat = Theme.Size.markS) { kind = AgentKind(session); self.side = side }
    init(kind: AgentKind, side: CGFloat = Theme.Size.markS) { self.kind = kind; self.side = side }

    var body: some View {
        AgentAvatarSurface(
            content: .brand(asset: kind.brand, letter: kind.letter, glyphSide: side, monochromeTint: .secondary,
                            letterFont: Theme.Font.labelHeavy, showsTileBackground: true, clampDynamicType: false),
            side: side,
            accessibilityLabel: kind.spoken,
            accessibilityID: "agent.mark"
        ) {
            if kind.surface == .cli {
                CommandLineBadge(side: side * 0.62).offset(x: side * 0.22, y: side * 0.18)
            }
        }
    }
}

/// The command line's badge (#6390): </> on a small dark tile, ringed in the page's color.
private struct CommandLineBadge: View {
    var side: CGFloat

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Theme.Radius.thumbnail, style: .continuous)
        ThemedIcon(Theme.Icon.commandLine, fitted: true)
            .fontWeight(.bold)
            .foregroundStyle(Theme.pageBackground)
            .padding(side * 0.18)
            .scaledFrame(width: side, height: side)
            .background(Color.primary, in: shape)
            .overlay(shape.strokeBorder(Theme.pageBackground, lineWidth: Theme.Size.line))
            .accessibilityHidden(true)
    }
}
