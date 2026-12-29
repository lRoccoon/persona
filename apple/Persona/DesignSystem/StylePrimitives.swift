import BeautifulUI
import SwiftUI

/// Centralized style-dispatch helpers inside `DesignSystem` so business views avoid reading `AppStyle.current` directly.
nonisolated enum StyleDispatch {
    static func usesBeautifulUI(for style: AppStyle = .current) -> Bool {
        style.usesBeautifulUI
    }

    static func sidebarUsesGlass(for spec: StyleSpec = .current) -> Bool {
        spec.usesGlass
    }

    static func ruleHeight(usesBeautifulUI: Bool = AppStyle.current.usesBeautifulUI) -> CGFloat {
        usesBeautifulUI ? Theme.Size.line : Theme.Size.hairline
    }

    static func bareListRowVerticalInset(usesBeautifulUI: Bool = AppStyle.current.usesBeautifulUI) -> CGFloat? {
        usesBeautifulUI ? 0 : nil
    }
}

/// Switches between a BeautifulUI-specific view tree and a classic Persona view tree inside `DesignSystem`.
struct StyleAdaptiveView<Beautiful: View, Plain: View>: View {
    private let beautiful: () -> Beautiful
    private let plain: () -> Plain

    init(@ViewBuilder beautiful: @escaping () -> Beautiful, @ViewBuilder plain: @escaping () -> Plain) {
        self.beautiful = beautiful
        self.plain = plain
    }

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            beautiful()
        } else {
            plain()
        }
    }
}

/// Renders its content only when the active style uses BeautifulUI components (e.g. style-specific explanatory footers).
struct BeautifulUIOnly<Content: View>: View {
    private let content: () -> Content

    init(@ViewBuilder content: @escaping () -> Content) {
        self.content = content
    }

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            content()
        }
    }
}

/// Horizontal hairline divider matching the active style: card stroke (`Theme.Size.line`) under BeautifulUI,
/// system separator (`Theme.Size.hairline`) otherwise.
struct ThemedRule: View {
    var minWidth: CGFloat? = nil

    var body: some View {
        let beautiful = AppStyle.current.usesBeautifulUI
        Rectangle()
            .fill(Self.color(usesBeautifulUI: beautiful))
            .frame(height: StyleDispatch.ruleHeight(usesBeautifulUI: beautiful))
            .frame(minWidth: minWidth, maxWidth: .infinity)
    }

    static func color(usesBeautifulUI: Bool = AppStyle.current.usesBeautifulUI) -> Color {
        if usesBeautifulUI { return Theme.cardStroke }
        #if canImport(UIKit)
        return Color(uiColor: .separator)
        #else
        return Color.secondary.opacity(0.25)
        #endif
    }
}

/// Compact inline spinner used in list rows and action buttons: `BUISpinner` under BeautifulUI, mini `ProgressView` otherwise.
struct ThemedMiniSpinner: View {
    var size: CGFloat = Theme.Size.dotXL

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            BUISpinner(size: size)
        } else {
            ProgressView().controlSize(.mini)
        }
    }
}

/// Compact colored tag capsule: `BUIHueTag` under BeautifulUI, soft tinted capsule otherwise.
struct ThemedHueTag: View {
    var title: String
    var color: Color

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            BUIHueTag(title, base: color)
        } else {
            Text(title)
                .font(Theme.Font.labelStrong)
                .lineLimit(1)
                .foregroundStyle(color)
                .padding(.horizontal, Theme.Space.s)
                .padding(.vertical, Theme.Space.xxs)
                .background(Capsule().fill(color.opacity(0.14)))
        }
    }
}

/// Non-truncating inline status pill (e.g. tool task badges): `BUIPill` under BeautifulUI, filled well capsule otherwise.
struct ThemedStatusPill: View {
    var text: String
    var isError = false

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            BUIPill(text, tone: isError ? .red : .neutral, truncates: false)
        } else {
            Text(text)
                .font(Theme.Font.label)
                .foregroundStyle(isError ? Theme.danger : Color.secondary)
                .lineLimit(1)
                .fixedSize()
                .padding(.horizontal, Theme.Space.sm)
                .padding(.vertical, Theme.Space.xxs)
                .background(Theme.Fill.well, in: .capsule)
        }
    }
}

/// Full-text inline error note rendered above composers: a rounded field-well alert card under BeautifulUI,
/// or a danger `Label` otherwise.
struct ThemedErrorNote: View {
    var text: String
    @Environment(\.buiTheme) private var theme

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                ThemedIcon(Theme.Icon.error)
                Text(text).fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 0)
            }
            .buiFont(.detail)
            .foregroundStyle(theme.colors.red)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.sm)
            .background(Theme.Fill.well, in: .rect(cornerRadius: theme.radii.card, style: .continuous))
            .accessibilityElement(children: .combine)
            .padding(.horizontal, Theme.Space.s)
        } else {
            Label(text, systemImage: Theme.Icon.error)
                .font(Theme.Font.caption)
                .foregroundStyle(Theme.danger)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.horizontal, Theme.Space.l)
        }
    }
}

/// Metric stat tile: `BUIStatTile` under BeautifulUI, or a compact `.card` tile with a custom meter slot otherwise.
struct ThemedStatTile<Meter: View>: View {
    enum Severity: Equatable, Sendable {
        case normal
        case warning
        case critical

        nonisolated var pillTone: BUIPill.Tone {
            switch self {
            case .normal: .neutral
            case .warning: .orange
            case .critical: .red
            }
        }
    }

    var title: String
    var beautifulTitle: String
    var severityLabel: String?
    var severityColor: Color
    var value: String
    var detail: String?
    var fraction: Double?
    var severity: Severity
    @ViewBuilder var meter: () -> Meter

    init(
        title: String,
        beautifulTitle: String? = nil,
        severityLabel: String? = nil,
        severityColor: Color = .secondary,
        value: String,
        detail: String?,
        fraction: Double?,
        severity: Severity = .normal,
        @ViewBuilder meter: @escaping () -> Meter
    ) {
        self.title = title
        self.beautifulTitle = beautifulTitle ?? title
        self.severityLabel = severityLabel
        self.severityColor = severityColor
        self.value = value
        self.detail = detail
        self.fraction = fraction
        self.severity = severity
        self.meter = meter
    }

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            BUIStatTile(beautifulTitle, value: value, detail: detail ?? " ", tone: severity.pillTone, progress: fraction)
        } else {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.xs) {
                    Text(title).font(Theme.Font.label).foregroundStyle(.secondary)
                    if severity != .normal, let severityLabel {
                        HStack(spacing: Theme.Space.xxs) {
                            ThemedIcon(Theme.Icon.errorFilled).foregroundStyle(severityColor)
                            Text(severityLabel).foregroundStyle(.secondary)
                        }
                        .font(Theme.Font.labelStrong)
                        .lineLimit(1)
                    }
                }
                Text(value).font(Theme.Font.title.monospacedDigit()).lineLimit(1).minimumScaleFactor(0.6)
                Text(detail ?? " ").font(Theme.Font.label.monospacedDigit()).foregroundStyle(.secondary).lineLimit(1).minimumScaleFactor(0.7)
                meter()
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .card(padding: Theme.Space.m)
            .accessibilityElement(children: .combine)
        }
    }
}

/// Plain-style well capsule label for count-bearing chips (used alongside `BUIFilterChip` via `StyleAdaptiveView`).
struct ThemedCountChipLabel: View {
    var title: String
    var symbol: String
    var count: Int

    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            ThemedIcon(symbol).font(Theme.Font.labelStrong)
            Text(title).lineLimit(1)
            Text("\(count)").monospacedDigit().foregroundStyle(.secondary)
        }
        .font(Theme.Font.labelMedium)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.sm)
        .background(Theme.Fill.well, in: .capsule)
        .foregroundStyle(Color.primary)
    }
}

/// Plain-style status-bearing capsule label (e.g. subagent switcher) with shared status-dot mapping for `BUIFilterChip`.
struct ThemedStatusChipLabel: View {
    var title: String
    var symbol: String?
    var running: Bool
    var done: Bool
    var isActive: Bool
    var plainMaxWidth: CGFloat? = nil

    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            if running {
                ProgressView().controlSize(.mini)
            } else if done {
                ThemedIcon(Theme.Icon.successFilled).font(Theme.Font.label).foregroundStyle(Theme.positive)
            } else if let symbol {
                ThemedIcon(symbol).font(Theme.Font.labelStrong)
            }
            Text(title).lineLimit(1).frame(maxWidth: plainMaxWidth)
        }
        .font(isActive ? Theme.Font.labelStrong : Theme.Font.labelMedium)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.sm)
        .background(isActive ? Theme.accent.opacity(0.15) : Theme.Fill.well, in: .capsule)
        .overlay(Capsule().stroke(isActive ? Theme.accent.opacity(0.45) : .clear, lineWidth: Theme.Size.line))
        .foregroundStyle(isActive ? Theme.accent : Color.primary)
    }

    nonisolated static func dotColor(running: Bool, done: Bool) -> Color? {
        if running { return Theme.busy }
        if done { return Theme.positive }
        return nil
    }
}
