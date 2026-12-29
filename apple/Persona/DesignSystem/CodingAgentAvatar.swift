import SwiftUI

/// Primary identity for a coding Agent: resolves the Agent/harness brand mark (`Theme.Brand`) first so switching models
/// never changes a known Agent's icon (Principle 5). Falls back to model vendor only when the Agent is unrecognized
/// (or bare Paseo without a branded launcher/label), and finally to a single uppercase monogram letter.
/// Pure data, testable without SwiftUI rendering and aligned with Web's `resolveCodingAgentAvatar`.
nonisolated struct CodingAgentIdentity: Equatable, Sendable {
    var brand: String?
    var name: String
    var letter: String
    var model: String?

    init(brand: String?, name: String, model: String? = nil) {
        self.brand = brand
        self.name = name
        self.letter = AgentKind.monogramLetter(for: name)
        self.model = model
    }

    /// Resolves avatar identity directly from a driver descriptor: uses its built-in brand mark when available,
    /// and degrades unknown drivers cleanly to a letter-block monogram using `brand.glyph` or `displayName`.
    init(descriptor: DriverDescriptorWire, model: String? = nil) {
        let resolved = AgentKind.resolveDescriptor(descriptor, agent: descriptor.family?.rawValue)
        self.brand = resolved.brand
        self.name = resolved.name
        self.letter = resolved.letter
        self.model = model
    }

    /// Resolves avatar identity for a `Launcher`: prefers its wire `driver` descriptor when present,
    /// falls back to the built-in brand table and model vendor for older hubs without descriptors.
    init(launcher: Launcher, model: String? = nil) {
        let modelValue = model ?? launcher.model
        self.model = modelValue
        if let descriptor = launcher.driver {
            let resolved = AgentKind.resolveDescriptor(descriptor, agent: launcher.runtimeAgent, fallbackName: launcher.title)
            self.brand = resolved.brand
            self.name = resolved.name
            self.letter = resolved.letter
            return
        }
        let kind = AgentKind(launcher: launcher)
        if let brand = kind.brand {
            self.brand = brand
            self.name = kind.name
            self.letter = kind.letter
            return
        }
        if let vendor = Self.modelVendor(named: modelValue) {
            self.brand = vendor.brand
            self.name = vendor.name
            self.letter = AgentKind.monogramLetter(for: vendor.name)
            return
        }
        self.brand = nil
        self.name = kind.name
        self.letter = kind.letter
    }

    init(_ session: Session) {
        let kind = AgentKind(session)
        let rawAgent = (session.agent ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        // The model it was asked to run before its first reply names one (`Session.shownModel`, the web's sessionDisplayModel).
        let modelValue = session.shownModel
        self.model = modelValue

        let explicitHint = Session.namesOnlyEngine(agent: session.agent, label: session.agentLabelHint)
            ? nil
            : session.agentLabelHint

        // Known Agent/harness identity always wins so switching models never swaps the icon.
        if let brand = kind.brand,
           rawAgent != MachineEngine.paseo.rawValue
               || AgentKind.brand(named: session.launcher) != nil
               || AgentKind.brand(named: explicitHint) != nil {
            let displayName = AgentKind.canonicalProductName(forBrand: brand, rawName: kind.name, explicitHint: explicitHint)
            self.brand = brand
            self.name = displayName
            self.letter = AgentKind.monogramLetter(for: displayName)
            return
        }

        if let vendor = Self.modelVendor(named: modelValue) {
            self.brand = vendor.brand
            self.name = vendor.name
            self.letter = AgentKind.monogramLetter(for: vendor.name)
            return
        }

        let cleanHint = (explicitHint?.trimmingCharacters(in: .whitespacesAndNewlines))
            .flatMap { $0.isEmpty ? nil : $0 }
        let cleanLauncher = (session.launcher?.trimmingCharacters(in: .whitespacesAndNewlines))
            .flatMap { $0.isEmpty ? nil : $0 }
        let trimmedKind = kind.name.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanKind = trimmedKind.isEmpty
            || Session.namesOnlyEngine(agent: rawAgent, label: trimmedKind) ? nil : trimmedKind
        let fallbackName = cleanHint ?? cleanKind ?? "Agent"
        let letterSource = cleanHint
            ?? cleanKind
            ?? cleanLauncher
            ?? modelValue
            ?? fallbackName
        self.brand = nil
        self.name = fallbackName
        self.letter = AgentKind.monogramLetter(for: letterSource)
    }

    /// Maps a model ID (including vendor-prefixed gateway IDs like `google-antigravity/gemini-4-argon:high`
    /// or `anthropic/claude-sonnet-4-6[1m]`) to a bundled vendor mark when available.
    static func modelVendor(named model: String?) -> (brand: String, name: String)? {
        guard let raw = model?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(), !raw.isEmpty else {
            return nil
        }
        let withoutContext: String
        if let bracket = raw.firstIndex(of: "["), raw.hasSuffix("]") {
            withoutContext = String(raw[..<bracket])
        } else {
            withoutContext = raw
        }
        let parts = withoutContext.split(separator: "/").map(String.init)
        let last = parts.last ?? withoutContext
        let stem = String(last.split(separator: ":", maxSplits: 1).first ?? Substring(last))
            .trimmingCharacters(in: .whitespacesAndNewlines)
        let prefix = parts.count > 1 ? parts.dropLast().joined(separator: "/") : ""

        if stem.hasPrefix("claude") || prefix.contains("anthropic") {
            return (Theme.Brand.claude, "Claude")
        }
        if stem.hasPrefix("gpt") || stem.hasPrefix("chatgpt") || stem.hasPrefix("codex")
            || Self.isOpenAIReasoningModel(stem) || prefix.contains("openai") {
            return (Theme.Brand.openAI, "OpenAI")
        }
        if stem.hasPrefix("gemini") || prefix.contains("gemini") {
            return (Theme.Brand.gemini, "Gemini")
        }
        if stem.hasPrefix("deepseek") || prefix.contains("deepseek") {
            return (Theme.Brand.dsh, "DeepSeek")
        }
        if stem.hasPrefix("kimi") || prefix.contains("moonshot") || prefix.contains("kimi") {
            return (Theme.Brand.kimi, "Kimi")
        }
        if stem.hasPrefix("grok") || prefix.contains("xai") || prefix.contains("grok") {
            return (Theme.Brand.grok, "Grok")
        }
        return nil
    }

    private static func isOpenAIReasoningModel(_ stem: String) -> Bool {
        for p in ["o1", "o3", "o4"] where stem == p || stem.hasPrefix(p + "-") || stem.hasPrefix(p + ".") {
            return true
        }
        return false
    }
}

/// Hosting software / engine that owns a coding Agent session (`orca`, `herdr`, `herdr-core`, `paseo`,
/// `t3code`, `cindy`, `tern`, `rex`, `botmux`, or a future custom host).
nonisolated enum HostingEngine: Equatable, Hashable, Sendable {
    case orca
    case herdr
    case herdrCore
    case paseo
    case t3code
    case cindy
    case tern
    case rex
    case botmux
    case custom(String)

    static let allKnown: [HostingEngine] = [
        .orca, .herdr, .herdrCore, .paseo, .t3code, .cindy, .tern, .rex, .botmux,
    ]

    init?(id raw: String?) {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(), !trimmed.isEmpty else {
            return nil
        }
        switch trimmed {
        case "orca": self = .orca
        case "herdr": self = .herdr
        case "herdr-core": self = .herdrCore
        case "paseo": self = .paseo
        case "t3code": self = .t3code
        case "cindy": self = .cindy
        case "tern": self = .tern
        case "rex": self = .rex
        case "botmux": self = .botmux
        default: self = .custom(trimmed)
        }
    }

    /// Resolves the hosting engine from a session's `host`, known `spaceKind`, `paneID` prefix (`hostKind`),
    /// or runtime `sourceInstanceID`. Returns nil for unhosted/standalone sessions.
    static func of(_ session: Session) -> HostingEngine? {
        if let explicit = HostingEngine(id: session.host) {
            return explicit
        }
        if let space = HostingEngine(id: session.spaceKind), !space.isCustom {
            return space
        }
        if let paneHost = HostingEngine(id: session.hostKind) {
            return paneHost
        }
        if session.sourceKind == "runtime",
           let runtimeHost = HostingEngine(id: session.sourceInstanceID),
           !runtimeHost.isCustom {
            return runtimeHost
        }
        if session.agentSurface == HostingEngine.t3code.id {
            return .t3code
        }
        return nil
    }

    var isCustom: Bool {
        if case .custom = self { return true }
        return false
    }

    var id: String {
        switch self {
        case .orca: "orca"
        case .herdr: "herdr"
        case .herdrCore: "herdr-core"
        case .paseo: "paseo"
        case .t3code: "t3code"
        case .cindy: "cindy"
        case .tern: "tern"
        case .rex: "rex"
        case .botmux: "botmux"
        case .custom(let raw): raw
        }
    }

    var displayName: String {
        switch self {
        case .orca: "Orca"
        case .herdr: "herdr"
        case .herdrCore: "Herdr App"
        case .paseo: "Paseo"
        case .t3code: "T3 Code"
        case .cindy: "Cindy"
        case .tern: "Tern"
        case .rex: "Rex"
        case .botmux: "botmux"
        case .custom(let raw): raw
        }
    }

    var letter: String {
        AgentKind.monogramLetter(for: displayName)
    }

    var badgeColor: Color {
        switch self {
        case .orca: EngineBadgeTokens.orca
        case .herdr: EngineBadgeTokens.herdr
        case .herdrCore: EngineBadgeTokens.herdrCore
        case .paseo: EngineBadgeTokens.paseo
        case .t3code: EngineBadgeTokens.t3code
        case .cindy: EngineBadgeTokens.cindy
        case .tern: EngineBadgeTokens.tern
        case .rex: EngineBadgeTokens.rex
        case .botmux: EngineBadgeTokens.botmux
        case .custom: EngineBadgeTokens.custom
        }
    }
}

/// Pure view model for `CodingAgentAvatar`, combining the Agent/fallback identity and optional hosting engine.
nonisolated struct CodingAgentAvatarModel: Equatable, Sendable {
    var identity: CodingAgentIdentity
    var engine: HostingEngine?

    init(identity: CodingAgentIdentity, engine: HostingEngine?) {
        self.identity = identity
        self.engine = engine
    }

    init(_ session: Session, showEngineBadge: Bool = true) {
        self.identity = CodingAgentIdentity(session)
        self.engine = showEngineBadge ? HostingEngine.of(session) : nil
    }

    init(descriptor: DriverDescriptorWire, engine: HostingEngine? = nil, model: String? = nil) {
        self.identity = CodingAgentIdentity(descriptor: descriptor, model: model)
        self.engine = engine
    }

    init(launcher: Launcher, engine: HostingEngine? = nil, model: String? = nil) {
        self.identity = CodingAgentIdentity(launcher: launcher, model: model)
        self.engine = engine
    }

    /// Accessible name combining Agent and hosting engine (e.g. "Claude Code · Orca").
    var spokenLabel: String {
        if let engine {
            return "\(identity.name) · \(engine.displayName)"
        }
        return identity.name
    }
}

/// Device-local presentation preferences for `CodingAgentAvatar` (`Settings › Appearance`).
nonisolated enum AgentIconPrefs {
    enum Backdrop: String, CaseIterable, Identifiable, Equatable, Sendable {
        case none
        case circle
        var id: String { rawValue }

        var title: String {
            switch self {
            case .none: String(localized: "Bare")
            case .circle: String(localized: "Circle")
            }
        }
    }

    static let backdropKey = "persona.agentIconBackdrop"
    static let showEngineBadgeKey = "persona.agentEngineBadge"
}

/// Reusable bare colored coding Agent mark with a bold cutout hosting-engine corner badge:
/// - Main icon: bare Agent brand mark (colored for Claude/TRAE/Antigravity/Gemini/DeepSeek, foreground-adaptive for monochrome brands, or a compact monogram tile fallback), or inside a circular card disc when opted in (`AgentIconPrefs.Backdrop.circle`).
/// - Bottom-trailing corner: bold full-bleed official hosting-engine mark (`HostingEngineBadge`) with a surface-matched cutout halo.
/// - Top-trailing corner: optional live `StatusDot`, kept separate from the icon's accessibility element so VoiceOver announces both.
struct CodingAgentAvatar: View {
    struct Status: Equatable {
        var state: AgentState
        var size: CGFloat
        var waiting: Bool
        var justFinished: Bool
        /// Its view's phase is error (docs/protocol/agent-states.md "Five phases"): a red dot.
        var error = false
    }

    var model: CodingAgentAvatarModel
    var side: CGFloat = Theme.Size.iconL
    var ringColor: Color = Theme.card
    var status: Status? = nil
    var decorative = false
    var backdropOverride: AgentIconPrefs.Backdrop? = nil
    var engineBadgeOverride: Bool? = nil

    @StoredValue(AgentIconPrefs.backdropKey) private var backdropRaw = AgentIconPrefs.Backdrop.none.rawValue
    @StoredValue(AgentIconPrefs.showEngineBadgeKey) private var engineBadgePref = true

    init(
        session: Session,
        side: CGFloat = Theme.Size.iconL,
        ringColor: Color = Theme.card,
        status: Status? = nil,
        showEngineBadge: Bool = true,
        decorative: Bool = false,
        backdropOverride: AgentIconPrefs.Backdrop? = nil,
        engineBadgeOverride: Bool? = nil
    ) {
        self.model = CodingAgentAvatarModel(session, showEngineBadge: showEngineBadge)
        self.side = side
        self.ringColor = ringColor
        self.status = status
        self.decorative = decorative
        self.backdropOverride = backdropOverride
        self.engineBadgeOverride = engineBadgeOverride
    }

    init(
        model: CodingAgentAvatarModel,
        side: CGFloat = Theme.Size.iconL,
        ringColor: Color = Theme.card,
        status: Status? = nil,
        decorative: Bool = false,
        backdropOverride: AgentIconPrefs.Backdrop? = nil,
        engineBadgeOverride: Bool? = nil
    ) {
        self.model = model
        self.side = side
        self.ringColor = ringColor
        self.status = status
        self.decorative = decorative
        self.backdropOverride = backdropOverride
        self.engineBadgeOverride = engineBadgeOverride
    }

    private var effectiveBackdrop: AgentIconPrefs.Backdrop {
        backdropOverride ?? AgentIconPrefs.Backdrop(rawValue: backdropRaw) ?? .none
    }

    private var effectiveEngine: HostingEngine? {
        (engineBadgeOverride ?? engineBadgePref) ? model.engine : nil
    }

    static func markSide(for side: CGFloat) -> CGFloat {
        let ratio = side >= Theme.Size.avatar ? EngineBadgeTokens.largeMarkRatio : EngineBadgeTokens.markRatio
        return side * ratio
    }

    static func badgeSide(for side: CGFloat) -> CGFloat {
        min(EngineBadgeTokens.badgeMaxSide, max(EngineBadgeTokens.badgeMinSide, side * EngineBadgeTokens.badgeRatio))
    }

    static func badgeOffset(for side: CGFloat) -> CGFloat {
        side <= Theme.Size.iconXS ? EngineBadgeTokens.compactCornerOffset : EngineBadgeTokens.cornerOffset
    }

    var body: some View {
        let usesCircle = effectiveBackdrop == .circle
        let rawMarkSide = Self.markSide(for: side)
        let glyphSide = usesCircle ? rawMarkSide * 0.72 : rawMarkSide
        let badgeOffset = Self.badgeOffset(for: side)
        AgentAvatarSurface(
            content: .brand(
                asset: model.identity.brand,
                letter: model.identity.letter,
                glyphSide: glyphSide,
                monochromeTint: .primary,
                letterFont: side >= Theme.Size.wellXS ? Theme.Font.secondaryStrong : Theme.Font.labelHeavy,
                showsTileBackground: !usesCircle,
                clampDynamicType: true
            ),
            side: side,
            backdrop: usesCircle ? .circle : .none,
            statusOverlay: status.map {
                .init(
                    status: $0,
                    alignment: .topTrailing,
                    ringColor: ringColor,
                    ringPadding: Theme.Size.rule,
                    offset: CGSize(width: EngineBadgeTokens.cornerOffset, height: -EngineBadgeTokens.cornerOffset),
                    decorative: decorative
                )
            },
            accessibilityLabel: effectiveEngine == nil ? model.identity.name : model.spokenLabel,
            decorative: decorative,
            accessibilityID: "agent.mark"
        ) {
            if let engine = effectiveEngine {
                HostingEngineBadge(engine: engine, side: Self.badgeSide(for: side), ringColor: ringColor)
                    .offset(x: badgeOffset, y: badgeOffset)
            }
        }
    }
}

/// Compact bold full-bleed hosting-engine mark with a surface-matched cutout halo (no solid circle disc).
struct HostingEngineBadge: View {
    var engine: HostingEngine
    var side: CGFloat = Theme.Size.markXS
    var ringColor: Color = Theme.card

    var body: some View {
        engineGlyph
            .scaledFrame(width: side, height: side)
            .accessibilityHidden(true)
    }

    private var cutoutWidth: CGFloat {
        max(Theme.Size.lineMedium, side * EngineBadgeTokens.cutoutFactor)
    }

    private var strokeStyle: StrokeStyle {
        StrokeStyle(
            lineWidth: max(Theme.Size.line, side * EngineBadgeTokens.strokeFactor),
            lineCap: .round,
            lineJoin: .round
        )
    }

    private var cutoutStrokeStyle: StrokeStyle {
        StrokeStyle(
            lineWidth: max(Theme.Size.line, side * EngineBadgeTokens.strokeFactor) + cutoutWidth * 2,
            lineCap: .round,
            lineJoin: .round
        )
    }

    private func cutoutFilled<S: Shape>(_ shape: S, eoFill: Bool = false) -> some View {
        ZStack {
            shape.stroke(ringColor, style: StrokeStyle(lineWidth: cutoutWidth * 2, lineCap: .round, lineJoin: .round))
            shape.fill(engine.badgeColor, style: FillStyle(eoFill: eoFill))
        }
    }

    private func cutoutStroked<S: Shape>(_ shape: S) -> some View {
        ZStack {
            shape.stroke(ringColor, style: cutoutStrokeStyle)
            shape.stroke(engine.badgeColor, style: strokeStyle)
        }
    }

    @ViewBuilder private var engineGlyph: some View {
        switch engine {
        case .orca:
            cutoutFilled(OrcaGlyph())
        case .herdr:
            cutoutFilled(HerdrGlyph(), eoFill: true)
        case .herdrCore:
            let inset = side * (34.0 / 896.0)
            let frameWidth = side * (68.0 / 896.0)
            let outerRadius = side * (202.0 / 896.0)
            let tileShape = RoundedRectangle(cornerRadius: outerRadius, style: .continuous).inset(by: inset)
            ZStack {
                tileShape.stroke(ringColor, lineWidth: frameWidth + cutoutWidth * 2)
                HerdrAppRamGlyph()
                    .stroke(ringColor, style: StrokeStyle(lineWidth: cutoutWidth * 2, lineCap: .round, lineJoin: .round))
                    .clipShape(RoundedRectangle(cornerRadius: outerRadius, style: .continuous))
                HerdrAppRamGlyph()
                    .fill(engine.badgeColor, style: FillStyle(eoFill: true))
                    .clipShape(tileShape)
                tileShape.stroke(engine.badgeColor, lineWidth: frameWidth)
            }
        case .paseo:
            cutoutStroked(PaseoGlyph())
        case .t3code:
            cutoutFilled(T3CodeGlyph())
        case .cindy:
            cutoutFilled(CindyGlyph(), eoFill: true)
        case .tern:
            cutoutStroked(TernGlyph())
        case .rex:
            cutoutFilled(RexGlyph())
        case .botmux:
            ZStack {
                BotmuxLinksShape().stroke(ringColor, style: cutoutStrokeStyle)
                BotmuxNodesShape().stroke(ringColor, style: StrokeStyle(lineWidth: cutoutWidth * 2, lineCap: .round, lineJoin: .round))
                BotmuxLinksShape().stroke(engine.badgeColor, style: strokeStyle)
                BotmuxNodesShape().fill(engine.badgeColor)
            }
        case .custom:
            let label = Text(engine.letter)
                .font(Theme.Font.labelHeavy)
                .minimumScaleFactor(0.4)
                .lineLimit(1)
                .dynamicTypeSize(...DynamicTypeSize.large)
            let d = cutoutWidth
            ZStack {
                ForEach(0..<8, id: \.self) { index in
                    let angle = Double(index) * (.pi / 4.0)
                    label
                        .foregroundStyle(ringColor)
                        .offset(x: cos(angle) * d, y: sin(angle) * d)
                        .accessibilityHidden(true)
                }
                label.foregroundStyle(engine.badgeColor)
            }
        }
    }
}

// MARK: - Hosting engine pure vector Shapes (zero GeometryReader; normalized to 16x16 / official proportions)

/// Official Orca sweeping silhouette (`stablyai/orca` `docs/site/public/docs/logo.svg`, normalized into 16x16).
private nonisolated struct OrcaGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let sx = min(rect.width, rect.height) / 319.0
        let sy = sx
        let yOff = rect.minY + (rect.height - 203.0 * sy) / 2.0
        let xOff = rect.minX + (rect.width - 319.0 * sx) / 2.0
        func pt(_ x: CGFloat, _ y: CGFloat) -> CGPoint {
            CGPoint(x: xOff + (x - 6.67) * sx, y: yOff + (y - 70.67) * sy)
        }
        return Path { p in
            // Upper sweeping fin + head wedge
            p.move(to: pt(177.81, 248.33))
            p.addCurve(to: pt(227.32, 172.67), control1: pt(201.63, 207.03), control2: pt(218.35, 181.48))
            p.addCurve(to: pt(247.40, 160.12), control1: pt(234.14, 165.97), control2: pt(237.40, 163.93))
            p.addCurve(to: pt(319.77, 122.88), control1: pt(281.98, 146.96), control2: pt(308.45, 133.33))
            p.addCurve(to: pt(296.33, 112.92), control1: pt(329.40, 113.99), control2: pt(329.11, 113.87))
            p.addCurve(to: pt(234.16, 124.24), control1: pt(260.61, 111.88), control2: pt(252.60, 113.34))
            p.addCurve(to: pt(191.41, 173.71), control1: pt(217.44, 134.12), control2: pt(199.96, 154.35))
            p.addCurve(to: pt(163.45, 261.62), control1: pt(188.84, 179.54), control2: pt(176.60, 218.02))
            p.addCurve(to: pt(162.58, 273.33), control1: pt(160.59, 271.10), control2: pt(160.42, 273.33))
            p.addCurve(to: pt(177.81, 248.33), control1: pt(163.03, 273.33), control2: pt(169.88, 262.08))
            p.closeSubpath()

            // Left fluke / lower sweep
            p.move(to: pt(112.67, 240.01))
            p.addCurve(to: pt(156.00, 231.18), control1: pt(128.00, 237.00), control2: pt(156.00, 232.00))
            p.addCurve(to: pt(181.92, 143.33), control1: pt(159.00, 222.00), control2: pt(173.00, 174.57))
            p.addCurve(to: pt(198.82, 70.67), control1: pt(195.00, 97.00), control2: pt(201.92, 70.67))
            p.addCurve(to: pt(182.10, 122.67), control1: pt(196.97, 70.67), control2: pt(194.75, 77.58))
            p.addCurve(to: pt(155.25, 202.39), control1: pt(160.31, 200.33), control2: pt(161.29, 197.41))
            p.addCurve(to: pt(119.14, 220.12), control1: pt(147.66, 208.65), control2: pt(130.21, 217.22))
            p.addCurve(to: pt(66.02, 218.10), control1: pt(102.05, 224.61), control2: pt(85.73, 223.99))
            p.addCurve(to: pt(32.38, 216.20), control1: pt(47.46, 212.56), control2: pt(42.88, 212.30))
            p.addCurve(to: pt(15.67, 228.19), control1: pt(26.51, 218.38), control2: pt(22.52, 221.24))
            p.addCurve(to: pt(6.67, 239.32), control1: pt(10.72, 233.21), control2: pt(6.67, 238.22))
            p.addCurve(to: pt(53.00, 241.29), control1: pt(6.67, 241.08), control2: pt(12.59, 241.33))
            p.addCurve(to: pt(112.67, 240.01), control1: pt(78.48, 241.26), control2: pt(105.33, 240.69))
            p.closeSubpath()

            // Dorsal eye / splash oval
            p.addEllipse(in: CGRect(
                x: xOff + (220.0 - 6.67) * sx,
                y: yOff + (90.0 - 70.67) * sy,
                width: 45.0 * sx,
                height: 17.5 * sy
            ))
        }
    }
}

/// Official Herdr ram silhouette (`herdrdev/herdr` `assets/logo.svg`, Apache-2.0).
private nonisolated struct HerdrGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width / 409.0, rect.height / 374.0)
        let xOff = rect.minX + (rect.width - 409.0 * s) / 2.0
        let yOff = rect.minY + (rect.height - 374.0 * s) / 2.0
        return Path { p in
            appendHerdrRamPath(to: &p) { x, y in
                CGPoint(
                    x: xOff + (x * 0.1 - 103.0) * s,
                    y: yOff + ((512.0 - y * 0.1) - 138.0) * s
                )
            }
        }
    }
}

/// Official Herdr App zoomed ram path (`herdrdev/herdr-app` `assets/icons/herdr-ui-icon-clean.svg`, Apache-2.0).
private nonisolated struct HerdrAppRamGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 896.0
        let xOff = rect.minX + (rect.width - 896.0 * s) / 2.0
        let yOff = rect.minY + (rect.height - 896.0 * s) / 2.0
        return Path { p in
            appendHerdrRamPath(to: &p) { x, y in
                CGPoint(
                    x: xOff + (-144.0 + x * 0.22) * s,
                    y: yOff + (903.0 - y * 0.22) * s
                )
            }
        }
    }
}

/// Shared ram silhouette path adapted from `herdrdev/herdr` `assets/logo.svg` (Apache-2.0).
private nonisolated func appendHerdrRamPath(to p: inout Path, pt: (CGFloat, CGFloat) -> CGPoint) {
    p.move(to: pt(2794, 3710))
    p.addCurve(to: pt(2435, 3496), control1: pt(2665, 3677), control2: pt(2495, 3575))
    p.addCurve(to: pt(2414, 3433), control1: pt(2414, 3468), control2: pt(2409, 3454))
    p.addCurve(to: pt(2613, 3241), control1: pt(2423, 3395), control2: pt(2568, 3255))
    p.addCurve(to: pt(2717, 3264), control1: pt(2645, 3230), control2: pt(2654, 3232))
    p.addCurve(to: pt(3192, 3221), control1: pt(2888, 3350), control2: pt(3071, 3334))
    p.addCurve(to: pt(3192, 2710), control1: pt(3342, 3083), control2: pt(3342, 2842))
    p.addCurve(to: pt(2806, 2712), control1: pt(3085, 2615), control2: pt(2914, 2616))
    p.addLine(to: pt(2760, 2752))
    p.addLine(to: pt(2749, 2723))
    p.addCurve(to: pt(2753, 2559), control1: pt(2733, 2683), control2: pt(2735, 2601))
    p.addCurve(to: pt(3205, 2385), control1: pt(2813, 2415), control2: pt(3017, 2337))
    p.addCurve(to: pt(3635, 3253), control1: pt(3565, 2477), control2: pt(3764, 2879))
    p.addCurve(to: pt(3460, 3520), control1: pt(3599, 3356), control2: pt(3554, 3426))
    p.addCurve(to: pt(3280, 3652), control1: pt(3389, 3592), control2: pt(3360, 3613))
    p.addCurve(to: pt(3113, 3714), control1: pt(3228, 3678), control2: pt(3153, 3706))
    p.addCurve(to: pt(2794, 3710), control1: pt(3017, 3735), control2: pt(2883, 3734))
    p.closeSubpath()
    p.move(to: pt(2183, 3695))
    p.addCurve(to: pt(1910, 3496), control1: pt(2067, 3663), control2: pt(1962, 3587))
    p.addCurve(to: pt(1880, 3438), control1: pt(1893, 3468), control2: pt(1880, 3442))
    p.addCurve(to: pt(1925, 3450), control1: pt(1880, 3434), control2: pt(1900, 3439))
    p.addCurve(to: pt(2219, 3526), control1: pt(1991, 3478), control2: pt(2145, 3518))
    p.addCurve(to: pt(2356, 3609), control1: pt(2283, 3533), control2: pt(2284, 3533))
    p.addCurve(to: pt(2425, 3688), control1: pt(2396, 3650), control2: pt(2427, 3686))
    p.addCurve(to: pt(2383, 3701), control1: pt(2423, 3690), control2: pt(2404, 3696))
    p.addCurve(to: pt(2183, 3695), control1: pt(2328, 3713), control2: pt(2243, 3711))
    p.closeSubpath()
    p.move(to: pt(2212, 3388))
    p.addCurve(to: pt(1653, 3147), control1: pt(2053, 3366), control2: pt(1822, 3266))
    p.addCurve(to: pt(1044, 2319), control1: pt(1354, 2937), control2: pt(1068, 2547))
    p.addCurve(to: pt(1169, 2001), control1: pt(1032, 2201), control2: pt(1084, 2068))
    p.addCurve(to: pt(1595, 1885), control1: pt(1265, 1925), control2: pt(1347, 1903))
    p.addCurve(to: pt(1849, 1856), control1: pt(1705, 1877), control2: pt(1819, 1864))
    p.addCurve(to: pt(2121, 1645), control1: pt(1974, 1822), control2: pt(2079, 1741))
    p.addCurve(to: pt(2151, 1518), control1: pt(2132, 1621), control2: pt(2145, 1564))
    p.addCurve(to: pt(2317, 1144), control1: pt(2171, 1348), control2: pt(2216, 1247))
    p.addCurve(to: pt(2380, 1077), control1: pt(2351, 1109), control2: pt(2380, 1079))
    p.addCurve(to: pt(2358, 1020), control1: pt(2380, 1076), control2: pt(2370, 1050))
    p.addCurve(to: pt(2344, 670), control1: pt(2329, 944), control2: pt(2321, 761))
    p.addCurve(to: pt(2655, 273), control1: pt(2386, 500), control2: pt(2502, 352))
    p.addCurve(to: pt(2775, 221), control1: pt(2699, 250), control2: pt(2753, 227))
    p.addCurve(to: pt(2826, 203), control1: pt(2797, 215), control2: pt(2820, 207))
    p.addCurve(to: pt(2848, 107), control1: pt(2831, 198), control2: pt(2841, 155))
    p.addCurve(to: pt(2865, 10), control1: pt(2854, 59), control2: pt(2862, 15))
    p.addCurve(to: pt(3996, 0), control1: pt(2869, 4), control2: pt(3280, 0))
    p.addLine(to: pt(5120, 0))
    p.addLine(to: pt(5120, 1584))
    p.addLine(to: pt(5120, 3169))
    p.addLine(to: pt(5065, 3150))
    p.addCurve(to: pt(4833, 2996), control1: pt(4981, 3121), control2: pt(4922, 3082))
    p.addLine(to: pt(4750, 2918))
    p.addLine(to: pt(4696, 2967))
    p.addCurve(to: pt(4305, 3127), control1: pt(4585, 3069), control2: pt(4463, 3118))
    p.addCurve(to: pt(4007, 3073), control1: pt(4192, 3133), control2: pt(4106, 3117))
    p.addLine(to: pt(3947, 3046))
    p.addLine(to: pt(3921, 3080))
    p.addCurve(to: pt(3794, 3208), control1: pt(3884, 3131), control2: pt(3801, 3214))
    p.addCurve(to: pt(3801, 3141), control1: pt(3791, 3204), control2: pt(3794, 3174))
    p.addCurve(to: pt(3780, 2785), control1: pt(3818, 3052), control2: pt(3808, 2873))
    p.addCurve(to: pt(3092, 2240), control1: pt(3677, 2457), control2: pt(3403, 2240))
    p.addCurve(to: pt(2719, 2377), control1: pt(2931, 2240), control2: pt(2819, 2281))
    p.addCurve(to: pt(2634, 2493), control1: pt(2682, 2412), control2: pt(2653, 2452))
    p.addCurve(to: pt(2758, 2900), control1: pt(2555, 2666), control2: pt(2626, 2900))
    p.addCurve(to: pt(2875, 2834), control1: pt(2802, 2900), control2: pt(2826, 2886))
    p.addCurve(to: pt(3113, 2825), control1: pt(2949, 2756), control2: pt(3042, 2752))
    p.addCurve(to: pt(3146, 3056), control1: pt(3173, 2887), control2: pt(3185, 2972))
    p.addCurve(to: pt(2908, 3178), control1: pt(3104, 3146), control2: pt(3026, 3186))
    p.addCurve(to: pt(2777, 3141), control1: pt(2858, 3174), control2: pt(2823, 3164))
    p.addCurve(to: pt(2601, 3101), control1: pt(2688, 3096), control2: pt(2655, 3089))
    p.addCurve(to: pt(2299, 3354), control1: pt(2509, 3121), control2: pt(2339, 3264))
    p.addCurve(to: pt(2277, 3399), control1: pt(2288, 3379), control2: pt(2278, 3399))
    p.addCurve(to: pt(2212, 3388), control1: pt(2276, 3398), control2: pt(2247, 3393))
    p.closeSubpath()
    p.move(to: pt(1956, 2883))
    p.addCurve(to: pt(2088, 2752), control1: pt(2071, 2795), control2: pt(2085, 2781))
    p.addCurve(to: pt(2079, 2703), control1: pt(2090, 2734), control2: pt(2086, 2712))
    p.addCurve(to: pt(1941, 2598), control1: pt(2072, 2695), control2: pt(2010, 2648))
    p.addCurve(to: pt(1790, 2515), control1: pt(1838, 2525), control2: pt(1811, 2510))
    p.addCurve(to: pt(1742, 2589), control1: pt(1755, 2523), control2: pt(1739, 2549))
    p.addCurve(to: pt(1825, 2681), control1: pt(1745, 2620), control2: pt(1754, 2631))
    p.addCurve(to: pt(1907, 2747), control1: pt(1869, 2712), control2: pt(1905, 2742))
    p.addCurve(to: pt(1838, 2805), control1: pt(1908, 2751), control2: pt(1877, 2778))
    p.addCurve(to: pt(1753, 2868), control1: pt(1799, 2833), control2: pt(1761, 2861))
    p.addCurve(to: pt(1757, 2962), control1: pt(1735, 2887), control2: pt(1737, 2940))
    p.addCurve(to: pt(1956, 2883), control1: pt(1789, 2997), control2: pt(1820, 2985))
    p.closeSubpath()
    p.move(to: pt(2484, 2795))
    p.addCurve(to: pt(2498, 2713), control1: pt(2507, 2771), control2: pt(2512, 2743))
    p.addLine(to: pt(2485, 2685))
    p.addLine(to: pt(2344, 2682))
    p.addCurve(to: pt(2186, 2699), control1: pt(2214, 2680), control2: pt(2202, 2681))
    p.addCurve(to: pt(2185, 2790), control1: pt(2163, 2725), control2: pt(2162, 2765))
    p.addCurve(to: pt(2336, 2810), control1: pt(2201, 2808), control2: pt(2217, 2810))
    p.addCurve(to: pt(2484, 2795), control1: pt(2441, 2810), control2: pt(2472, 2807))
    p.closeSubpath()
}

/// Official Paseo ribbon loop (`getpaseo/paseo` `assets/brand/marks/paseo-green.svg`).
private nonisolated struct PaseoGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 580.0
        let xOff = rect.minX - 60.0 * s
        let yOff = rect.minY - 60.0 * s
        func pt(_ x: CGFloat, _ y: CGFloat) -> CGPoint { CGPoint(x: xOff + x * s, y: yOff + y * s) }
        return Path { p in
            p.move(to: pt(456.84, 526.11))
            p.addCurve(to: pt(584.63, 356.15), control1: pt(515.0, 480.0), control2: pt(585.0, 405.0))
            p.addCurve(to: pt(515.0, 340.0), control1: pt(583.0, 324.0), control2: pt(550.0, 315.0))
            p.addCurve(to: pt(339.47, 541.02), control1: pt(470.0, 375.0), control2: pt(395.0, 475.0))
            p.addCurve(to: pt(140.0, 534.0), control1: pt(280.0, 595.0), control2: pt(190.0, 605.0))
            p.addCurve(to: pt(180.0, 343.0), control1: pt(100.0, 475.0), control2: pt(112.0, 375.0))
            p.addCurve(to: pt(315.96, 398.78), control1: pt(245.0, 312.0), control2: pt(316.0, 350.0))
            p.addCurve(to: pt(230.0, 426.0), control1: pt(316.0, 445.0), control2: pt(270.0, 462.0))
            p.addCurve(to: pt(160.0, 188.0), control1: pt(180.0, 370.0), control2: pt(150.0, 265.0))
            p.addCurve(to: pt(310.0, 129.0), control1: pt(172.0, 115.0), control2: pt(240.0, 98.0))
            p.addCurve(to: pt(454.0, 344.0), control1: pt(380.0, 165.0), control2: pt(454.0, 255.0))
            p.addCurve(to: pt(402.0, 469.0), control1: pt(454.0, 395.0), control2: pt(435.0, 432.0))
        }
    }
}

/// Official bold geometric T3 (`pingdotgg/t3code` `assets/prod/logo.svg`).
private nonisolated struct T3CodeGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 110.0
        let xOff = rect.minX - 8.0 * s
        let yOff = rect.minY + (rect.height - 92.0 * s) / 2.0 - 18.0 * s
        func pt(_ x: CGFloat, _ y: CGFloat) -> CGPoint { CGPoint(x: xOff + x * s, y: yOff + y * s) }
        return Path { p in
            // Bold T
            p.move(to: pt(33.45, 93))
            p.addLine(to: pt(33.45, 47.56))
            p.addLine(to: pt(15.53, 47.56))
            p.addLine(to: pt(15.53, 37))
            p.addLine(to: pt(64.33, 37))
            p.addLine(to: pt(64.33, 47.56))
            p.addLine(to: pt(46.41, 47.56))
            p.addLine(to: pt(46.41, 93))
            p.closeSubpath()
            // Bold 3
            p.move(to: pt(86.73, 93.96))
            p.addCurve(to: pt(65.37, 87.96), control1: pt(78.97, 93.96), control2: pt(71.29, 91.37))
            p.addLine(to: pt(70.41, 78.04))
            p.addCurve(to: pt(86.41, 83.08), control1: pt(75.02, 80.81), control2: pt(80.67, 83.08))
            p.addCurve(to: pt(96.89, 75.88), control1: pt(94.09, 82.44), control2: pt(96.89, 79.88))
            p.addCurve(to: pt(86.41, 69), control1: pt(96.06, 72.07), control2: pt(92.75, 69.61))
            p.addLine(to: pt(80.49, 69))
            p.addLine(to: pt(80.49, 60.44))
            p.addLine(to: pt(96.09, 42.76))
            p.addLine(to: pt(97.53, 47.4))
            p.addLine(to: pt(68.17, 47.4))
            p.addLine(to: pt(68.17, 37))
            p.addLine(to: pt(107.37, 37))
            p.addLine(to: pt(107.37, 45.4))
            p.addLine(to: pt(91.85, 63.08))
            p.addLine(to: pt(85.29, 59.32))
            p.addLine(to: pt(89.05, 59.32))
            p.addCurve(to: pt(109.93, 75.88), control1: pt(101.13, 60.87), control2: pt(109.93, 67.05))
            p.addCurve(to: pt(86.73, 93.96), control1: pt(109.09, 87.48), control2: pt(99.85, 93.96))
            p.closeSubpath()
        }
    }
}

/// Official Cindy monochrome silhouette + `>` mark (`makecindy/cindy` `logo-cindy.svg`, Apache-2.0).
private nonisolated struct CindyGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width / 19.2, rect.height / 20.9)
        let xOff = rect.minX + (rect.width - 19.2 * s) / 2.0
        let yOff = rect.minY + (rect.height - 20.9 * s) / 2.0
        func pt(_ x: CGFloat, _ y: CGFloat) -> CGPoint {
            CGPoint(x: xOff + (x - 2.4) * s, y: yOff + (y - 1.15) * s)
        }
        return Path { p in
            p.move(to: pt(18.163, 3.549))
            p.addCurve(to: pt(19.198, 4.64), control1: pt(18.561, 3.879), control2: pt(18.876, 4.238))
            p.addCurve(to: pt(19.411, 4.852), control1: pt(19.268, 4.71), control2: pt(19.339, 4.78))
            p.addCurve(to: pt(19.658, 5.099), control1: pt(19.492, 4.934), control2: pt(19.574, 5.015))
            p.addCurve(to: pt(19.807, 5.246), control1: pt(19.707, 5.148), control2: pt(19.756, 5.196))
            p.addCurve(to: pt(21.521, 10.044), control1: pt(20.975, 6.474), control2: pt(21.548, 8.384))
            p.addCurve(to: pt(20.977, 11.697), control1: pt(21.495, 10.615), control2: pt(21.368, 11.261))
            p.addCurve(to: pt(20.852, 11.805), control1: pt(20.936, 11.732), control2: pt(20.894, 11.768))
            p.addCurve(to: pt(20.852, 11.07), control1: pt(20.852, 11.562), control2: pt(20.852, 11.32))
            p.addCurve(to: pt(20.946, 13.369), control1: pt(20.633, 11.931), control2: pt(20.637, 12.526))
            p.addCurve(to: pt(20.72, 16.867), control1: pt(21.317, 14.501), control2: pt(21.213, 15.792))
            p.addCurve(to: pt(20.025, 17.775), control1: pt(20.364, 17.549), control2: pt(20.364, 17.549))
            p.addCurve(to: pt(20.068, 17.557), control1: pt(20.039, 17.703), control2: pt(20.054, 17.631))
            p.addCurve(to: pt(20.123, 17.275), control1: pt(20.077, 17.511), control2: pt(20.077, 17.511))
            p.addCurve(to: pt(20.178, 16.994), control1: pt(20.141, 17.183), control2: pt(20.159, 17.09))
            p.addCurve(to: pt(20.209, 16.764), control1: pt(20.188, 16.919), control2: pt(20.198, 16.843))
            p.addCurve(to: pt(20.117, 16.673), control1: pt(20.178, 16.734), control2: pt(20.148, 16.704))
            p.addCurve(to: pt(20.088, 16.915), control1: pt(20.107, 16.753), control2: pt(20.098, 16.833))
            p.addCurve(to: pt(18.463, 19.244), control1: pt(19.896, 17.855), control2: pt(19.189, 18.653))
            p.addCurve(to: pt(16.902, 19.796), control1: pt(17.965, 19.568), control2: pt(17.495, 19.757))
            p.addCurve(to: pt(17.361, 19.336), control1: pt(17.054, 19.644), control2: pt(17.205, 19.492))
            p.addCurve(to: pt(16.81, 19.428), control1: pt(17.086, 19.336), control2: pt(17.086, 19.336))
            p.addCurve(to: pt(16.242, 19.434), control1: pt(16.621, 19.435), control2: pt(16.431, 19.436))
            p.addCurve(to: pt(15.939, 19.431), control1: pt(16.142, 19.433), control2: pt(16.042, 19.432))
            p.addCurve(to: pt(15.708, 19.428), control1: pt(15.863, 19.43), control2: pt(15.787, 19.429))
            p.addCurve(to: pt(15.983, 19.244), control1: pt(15.799, 19.368), control2: pt(15.89, 19.307))
            p.addCurve(to: pt(15.725, 19.251), control1: pt(15.898, 19.247), control2: pt(15.813, 19.249))
            p.addCurve(to: pt(15.381, 19.256), control1: pt(15.611, 19.253), control2: pt(15.498, 19.254))
            p.addCurve(to: pt(15.042, 19.262), control1: pt(15.269, 19.258), control2: pt(15.157, 19.26))
            p.addCurve(to: pt(14.055, 19.061), control1: pt(14.677, 19.243), control2: pt(14.4, 19.174))
            p.addCurve(to: pt(14.347, 18.24), control1: pt(14.149, 18.786), control2: pt(14.248, 18.513))
            p.addCurve(to: pt(14.429, 18.003), control1: pt(14.374, 18.162), control2: pt(14.401, 18.084))
            p.addCurve(to: pt(14.908, 17.298), control1: pt(14.638, 17.438), control2: pt(14.638, 17.438))
            p.addCurve(to: pt(15.823, 17.494), control1: pt(15.231, 17.321), control2: pt(15.513, 17.399))
            p.addCurve(to: pt(17.361, 17.683), control1: pt(16.353, 17.646), control2: pt(16.809, 17.746))
            p.addCurve(to: pt(17.918, 16.902), control1: pt(17.713, 17.485), control2: pt(17.801, 17.281))
            p.addCurve(to: pt(18.372, 16.122), control1: pt(18.096, 16.333), control2: pt(18.096, 16.333))
            p.addCurve(to: pt(18.555, 16.122), control1: pt(18.432, 16.122), control2: pt(18.493, 16.122))
            p.addCurve(to: pt(18.538, 15.909), control1: pt(18.55, 16.051), control2: pt(18.544, 15.981))
            p.addCurve(to: pt(18.693, 15.533), control1: pt(18.555, 15.662), control2: pt(18.555, 15.662))
            p.addCurve(to: pt(18.848, 15.002), control1: pt(18.87, 15.345), control2: pt(18.853, 15.256))
            p.addCurve(to: pt(19.302, 14.17), control1: pt(18.875, 14.596), control2: pt(19.004, 14.442))
            p.addCurve(to: pt(19.509, 14.002), control1: pt(19.37, 14.114), control2: pt(19.439, 14.059))
            p.addCurve(to: pt(19.651, 13.601), control1: pt(19.658, 13.825), control2: pt(19.658, 13.825))
            p.addCurve(to: pt(19.29, 12.941), control1: pt(19.559, 13.348), control2: pt(19.446, 13.159))
            p.addCurve(to: pt(18.897, 11.606), control1: pt(18.966, 12.484), control2: pt(18.91, 12.168))
            p.addCurve(to: pt(18.892, 11.41), control1: pt(18.895, 11.541), control2: pt(18.894, 11.477))
            p.addCurve(to: pt(18.877, 10.788), control1: pt(18.886, 11.203), control2: pt(18.882, 10.996))
            p.addCurve(to: pt(18.739, 8.314), control1: pt(18.858, 9.96), control2: pt(18.837, 9.138))
            p.addCurve(to: pt(18.555, 8.314), control1: pt(18.678, 8.314), control2: pt(18.618, 8.314))
            p.addCurve(to: pt(18.504, 8.653), control1: pt(18.538, 8.426), control2: pt(18.521, 8.538))
            p.addCurve(to: pt(15.68, 12.413), control1: pt(18.133, 10.262), control2: pt(16.849, 11.349))
            p.addCurve(to: pt(14.115, 14.994), control1: pt(14.855, 13.168), control2: pt(14.222, 13.835))
            p.addCurve(to: pt(14.422, 16.856), control1: pt(14.099, 15.675), control2: pt(14.158, 16.228))
            p.addCurve(to: pt(13.595, 16.489), control1: pt(14.109, 16.759), control2: pt(13.87, 16.672))
            p.addCurve(to: pt(13.498, 16.833), control1: pt(13.563, 16.603), control2: pt(13.531, 16.716))
            p.addCurve(to: pt(12.467, 18.657), control1: pt(13.279, 17.493), control2: pt(12.925, 18.134))
            p.addCurve(to: pt(12.315, 19.07), control1: pt(12.309, 18.877), control2: pt(12.309, 18.877))
            p.addCurve(to: pt(12.677, 19.554), control1: pt(12.413, 19.269), control2: pt(12.522, 19.396))
            p.addCurve(to: pt(13.481, 20.634), control1: pt(12.985, 19.893), control2: pt(13.235, 20.25))
            p.addCurve(to: pt(13.585, 20.797), control1: pt(13.515, 20.688), control2: pt(13.55, 20.741))
            p.addCurve(to: pt(14.146, 22), control1: pt(14.146, 21.686), control2: pt(14.146, 21.686))
            p.addCurve(to: pt(12.993, 21.558), control1: pt(13.75, 21.874), control2: pt(13.374, 21.722))
            p.addCurve(to: pt(7.992, 20.622), control1: pt(11.378, 20.9), control2: pt(9.722, 20.714))
            p.addCurve(to: pt(8.101, 20.479), control1: pt(8.028, 20.575), control2: pt(8.064, 20.528))
            p.addCurve(to: pt(8.894, 19.394), control1: pt(8.37, 20.121), control2: pt(8.637, 19.761))
            p.addCurve(to: pt(9.056, 19.162), control1: pt(8.947, 19.317), control2: pt(9.001, 19.241))
            p.addCurve(to: pt(9.278, 18.785), control1: pt(9.187, 18.969), control2: pt(9.187, 18.969))
            p.addCurve(to: pt(9.077, 18.756), control1: pt(9.245, 18.78), control2: pt(9.245, 18.78))
            p.addCurve(to: pt(8.36, 18.418), control1: pt(8.797, 18.688), control2: pt(8.6, 18.576))
            p.addCurve(to: pt(8.36, 18.602), control1: pt(8.36, 18.478), control2: pt(8.36, 18.539))
            p.addCurve(to: pt(6.155, 17.224), control1: pt(7.479, 18.463), control2: pt(6.695, 17.922))
            p.addCurve(to: pt(5.696, 16.305), control1: pt(5.981, 16.926), control2: pt(5.832, 16.623))
            p.addCurve(to: pt(5.828, 16.747), control1: pt(5.74, 16.453), control2: pt(5.784, 16.6))
            p.addCurve(to: pt(5.903, 16.996), control1: pt(5.853, 16.829), control2: pt(5.877, 16.911))
            p.addCurve(to: pt(6.064, 17.499), control1: pt(5.954, 17.164), control2: pt(6.008, 17.332))
            p.addCurve(to: pt(4.318, 16.213), control1: pt(5.299, 17.281), control2: pt(4.772, 16.857))
            p.addCurve(to: pt(4.043, 12.631), control1: pt(3.714, 15.033), control2: pt(3.82, 13.901))
            p.addCurve(to: pt(3.308, 15.019), control1: pt(3.577, 13.432), control2: pt(3.387, 14.102))
            p.addCurve(to: pt(2.481, 13.274), control1: pt(2.824, 14.591), control2: pt(2.572, 13.903))
            p.addCurve(to: pt(4.944, 8.882), control1: pt(2.397, 11.547), control2: pt(3.913, 10.126))
            p.addCurve(to: pt(6.224, 6.822), control1: pt(5.479, 8.227), control2: pt(5.879, 7.592))
            p.addCurve(to: pt(7.533, 4.824), control1: pt(6.567, 6.064), control2: pt(6.997, 5.455))
            p.addCurve(to: pt(7.713, 4.599), control1: pt(7.593, 4.75), control2: pt(7.652, 4.675))
            p.addCurve(to: pt(18.163, 3.549), control1: pt(10.235, 1.556), control2: pt(15.063, 1.158))
            p.closeSubpath()
            p.move(to: pt(11.024, 12.539))
            p.addLine(to: pt(13.412, 14.009))
            p.addLine(to: pt(13.412, 14.56))
            p.addLine(to: pt(11.024, 16.03))
            p.addLine(to: pt(11.024, 15.203))
            p.addLine(to: pt(12.585, 14.284))
            p.addLine(to: pt(11.024, 13.366))
            p.addLine(to: pt(11.024, 12.539))
            p.closeSubpath()
        }
    }
}

/// Official Tern soaring wings + terminal cursor mark (`stencil.so/tern` `tn-mark`).
private nonisolated struct TernGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width / 15.4, rect.height / 10.9)
        let xOff = rect.minX + (rect.width - 15.4 * s) / 2.0
        let yOff = rect.minY + (rect.height - 10.9 * s) / 2.0
        func pt(_ x: CGFloat, _ y: CGFloat) -> CGPoint {
            CGPoint(x: xOff + (x - 0.3) * s, y: yOff + (y - 3.0) * s)
        }
        return Path { p in
            p.move(to: pt(1.75, 5.5))
            p.addCurve(to: pt(8, 7.85), control1: pt(4.15, 4.45), control2: pt(6.3, 5.05))
            p.addCurve(to: pt(14.25, 5.5), control1: pt(9.7, 5.05), control2: pt(11.85, 4.45))
            p.move(to: pt(5.75, 12.25))
            p.addLine(to: pt(10.25, 12.25))
        }
    }
}

private nonisolated struct RexGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.move(to: CGPoint(x: 1.5 * s, y: 13.0 * s))
            p.addLine(to: CGPoint(x: 3.2 * s, y: 3.6 * s))
            p.addLine(to: CGPoint(x: 8.0 * s, y: 7.4 * s))
            p.addLine(to: CGPoint(x: 12.8 * s, y: 3.6 * s))
            p.addLine(to: CGPoint(x: 14.5 * s, y: 13.0 * s))
            p.closeSubpath()
        }
    }
}

private nonisolated struct BotmuxLinksShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.move(to: CGPoint(x: 3.6 * s, y: 4.2 * s))
            p.addLine(to: CGPoint(x: 12.2 * s, y: 8.0 * s))
            p.addLine(to: CGPoint(x: 3.6 * s, y: 11.8 * s))
        }
    }
}

private nonisolated struct BotmuxNodesShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        let rSmall = 2.1 * s
        let rLarge = 2.2 * s
        return Path { p in
            p.addEllipse(in: CGRect(x: 3.5 * s - rSmall, y: 4.2 * s - rSmall, width: rSmall * 2, height: rSmall * 2))
            p.addEllipse(in: CGRect(x: 3.5 * s - rSmall, y: 11.8 * s - rSmall, width: rSmall * 2, height: rSmall * 2))
            p.addEllipse(in: CGRect(x: 12.5 * s - rLarge, y: 8.0 * s - rLarge, width: rLarge * 2, height: rLarge * 2))
        }
    }
}

extension CodingAgentAvatar.Status {
    /// A session's corner dot, read off its five-phase view (`Session.agentView`), as `StatusDot(session:)` does.
    init(session: Session, size: CGFloat, muted: Bool) {
        let view = session.agentView(muted: muted)
        self.init(state: view.legacyState, size: size, waiting: session.waitsInBackground,
                  justFinished: session.showsJustFinished(muted: muted), error: view.phase == .error)
    }
}
