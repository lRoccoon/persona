#if os(iOS)
import BeautifulUI
import SwiftUI
import Testing
@testable import Persona

/// Unit tests for the DesignSystem style-dispatch primitives (P2-4, #48980).
@MainActor
struct StylePrimitivesTests {
    @Test func styleDispatchMapsBeautifulUIAndGlassAcrossAllStyles() {
        for style in AppStyle.allCases {
            #expect(StyleDispatch.usesBeautifulUI(for: style) == (style == .beautiful))
            let spec = StyleSpec.compose(style: style, color: .style, persona: nil)
            #expect(StyleDispatch.sidebarUsesGlass(for: spec) == spec.usesGlass)
        }
        #expect(StyleDispatch.ruleHeight(usesBeautifulUI: true) == Theme.Size.line)
        #expect(StyleDispatch.ruleHeight(usesBeautifulUI: false) == Theme.Size.hairline)
        #expect(StyleDispatch.bareListRowVerticalInset(usesBeautifulUI: true) == 0)
        #expect(StyleDispatch.bareListRowVerticalInset(usesBeautifulUI: false) == nil)
    }

    @Test func composerInkResolvesPrimarySendAndSurfaceTokensPerStyle() {
        let theme = BUITheme.standard
        #expect(ComposerInk.primary(theme, usesBeautifulUI: true) == theme.colors.ink)
        #expect(ComposerInk.primary(theme, usesBeautifulUI: false) == Color.primary)

        #expect(ComposerInk.icon(theme, usesBeautifulUI: true) == theme.colors.ink2)
        #expect(ComposerInk.icon(theme, usesBeautifulUI: false) == Color.primary)

        #expect(ComposerInk.surface(theme, usesBeautifulUI: true) == theme.colors.surface)
        #expect(ComposerInk.surface(theme, usesBeautifulUI: false) == Theme.Shell.composer)

        #expect(ComposerInk.sendInk(theme, muted: false, usesBeautifulUI: true) == theme.colors.canvas)
        #expect(ComposerInk.sendInk(theme, muted: false, usesBeautifulUI: false) == Theme.Shell.inkText)
        #expect(ComposerInk.sendInk(theme, muted: true, usesBeautifulUI: true) == theme.colors.ink)
        #expect(ComposerInk.sendInk(theme, muted: true, usesBeautifulUI: false) == Theme.Shell.ink)

        #expect(ComposerInk.sendFill(theme, muted: false, usesBeautifulUI: true) == theme.colors.ink)
        #expect(ComposerInk.sendFill(theme, muted: false, usesBeautifulUI: false) == Theme.Shell.ink)
        #expect(ComposerInk.sendFill(theme, muted: true, usesBeautifulUI: true) == theme.colors.inset)
        #expect(ComposerInk.sendFill(theme, muted: true, usesBeautifulUI: false) == Theme.Shell.roundMuted)

        #expect(ComposerInk.surfaceCacheKey(colorScheme: .light, style: .beautiful) !=
                ComposerInk.surfaceCacheKey(colorScheme: .dark, style: .beautiful))
        #expect(ComposerInk.surfaceCacheKey(colorScheme: .light, style: .beautiful) !=
                ComposerInk.surfaceCacheKey(colorScheme: .light, style: .glass))
    }

    @Test func themedStatTileSeverityMapsToExpectedPillTone() {
        #expect(ThemedStatTile<EmptyView>.Severity.normal.pillTone == .neutral)
        #expect(ThemedStatTile<EmptyView>.Severity.warning.pillTone == .orange)
        #expect(ThemedStatTile<EmptyView>.Severity.critical.pillTone == .red)
    }

    @Test func themedStatusChipDotPrioritizesRunningOverDone() {
        #expect(ThemedStatusChipLabel.dotColor(running: true, done: false) == Theme.busy)
        #expect(ThemedStatusChipLabel.dotColor(running: true, done: true) == Theme.busy)
        #expect(ThemedStatusChipLabel.dotColor(running: false, done: true) == Theme.positive)
        #expect(ThemedStatusChipLabel.dotColor(running: false, done: false) == nil)
    }

    @Test func stylePrimitivesConstructCleanlyForBothStyles() {
        let original = AppStyle.current
        defer { AppStyle.current = original }

        for style in [AppStyle.glass, AppStyle.beautiful] {
            AppStyle.current = style
            _ = ThemedRule(minWidth: Theme.Space.l).body
            _ = ThemedMiniSpinner().body
            _ = ThemedHueTag(title: "Tag", color: Theme.accent).body
            _ = ThemedStatusPill(text: "Done", isError: false).body
            _ = ThemedStatusPill(text: "Failed", isError: true).body
            _ = ThemedErrorNote(text: "Error").body
            _ = ThemedCountChipLabel(title: "All", symbol: Theme.Icon.list, count: 3).body
            _ = ThemedStatusChipLabel(title: "Worker", symbol: nil, running: true, done: false, isActive: true).body
            _ = ThemedStatTile(title: "CPU", value: "42%", detail: "4 cores", fraction: 0.42, severity: .warning) { EmptyView() }.body
            _ = StyleAdaptiveView { Text("B") } plain: { Text("P") }.body
            _ = BeautifulUIOnly { Text("Only") }.body
            _ = SettingsSectionTitle("Section").body
            _ = SettingsInfoRow("Version", "1.0", code: true).body
            _ = SettingsStatusRow("Status", statusText: "Ready") { EmptyView() }.body
            _ = SettingsIconValueRow("Model", symbol: Theme.Icon.model, tint: Theme.accent) { Text("Auto") }.body
            var choice = "a"
            let binding = Binding(get: { choice }, set: { choice = $0 })
            _ = SettingsSegmentedRow("Mode", symbol: Theme.Icon.agents, tint: Theme.Hue.teal, options: [("a", "A"), ("b", "B")], selection: binding).body
            _ = Text("Row")
                .statusCapsuleSurface()
                .draftWellSurface()
                .buiActionButton(prominent: true)
                .bareListRowInsets()
                .plainButtonInBeautifulUI()
                .floatingCardListRow(wrapsInCard: true, appliesThemedRow: true)
                .stylePadding(beautiful: EdgeInsets(), plain: EdgeInsets())
        }
    }
}
#endif
