import Foundation
import Observation
import SwiftUI

/// Appearance and visual theme preferences extracted from `AppModel`: interface style, theme color, text size,
/// light/dark scheme, persona palette synchronization, and home-screen app icon mirroring.
///
/// Stored on its own `@Observable` class so views observing appearance settings track only appearance mutations
/// independently of session, interaction, or hub-lifecycle churn.
@Observable
final class AppearanceStore {
    /// Snapshot of appearance inputs that trigger a full tree rebuild in `RootView` (tokens are static; a persona's
    /// palette is its own primary and the colors under Match Avatar).
    nonisolated struct Look: Hashable {
        var style: AppStyle
        var color: ThemeColor
        var palette: PersonaPalette?
        var extensionPalette: ExtensionThemePalette? = nil
    }

    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let onStyleChange: (AppStyle) -> Void
    @ObservationIgnored private let onThemeColorChange: (ThemeColor) -> Void
    @ObservationIgnored private let onColorSchemeApply: (ColorSchemeChoice) -> Void
    @ObservationIgnored private let onPersonaPaletteApply: (PersonaPalette?) -> Void
    @ObservationIgnored var onColorSchemeDidChange: (() -> Void)?

    /// How the app is drawn (Settings › Interface Style); `RootView` rebuilds when it changes.
    var style: AppStyle {
        didSet {
            onStyleChange(style)
            if defaults.string(forKey: AppearanceChoice.styleKey) != style.rawValue {
                defaults.set(style.rawValue, forKey: AppearanceChoice.styleKey)
            }
        }
    }

    /// The app's colors (Settings › Appearance › Theme Color): the style's own, the persona's, or a fixed one.
    var themeColor: ThemeColor {
        didSet {
            onThemeColorChange(themeColor)
            if defaults.string(forKey: AppearanceChoice.colorKey) != themeColor.rawValue {
                defaults.set(themeColor.rawValue, forKey: AppearanceChoice.colorKey)
            }
        }
    }

    /// Small / Standard / Large on top of the system's text size (Settings › Interface Style › Text Size).
    var textSize: TextSize {
        didSet {
            if defaults.string(forKey: Self.textSizeKey) != textSize.rawValue {
                defaults.set(textSize.rawValue, forKey: Self.textSizeKey)
            }
        }
    }

    /// Match System / Light / Dark (Settings › Appearance › Light & Dark), applied to windows without rebuilding `look`.
    var colorScheme: ColorSchemeChoice {
        didSet {
            if defaults.string(forKey: ColorSchemeChoice.key) != colorScheme.rawValue {
                defaults.set(colorScheme.rawValue, forKey: ColorSchemeChoice.key)
            }
            onColorSchemeApply(colorScheme)
            onColorSchemeDidChange?()
        }
    }

    /// The home screen icon, mirroring the selected avatar's icon choice.
    let appIcon: AppIconModel

    static let textSizeKey = "ui.textSize"

    init(
        style: AppStyle,
        themeColor: ThemeColor = ThemeColor.current,
        textSize: TextSize = TextSize.current,
        colorScheme: ColorSchemeChoice = ColorSchemeChoice.current,
        appIcon: AppIconModel = AppIconModel.live(),
        defaults: UserDefaults = .standard,
        onStyleChange: @escaping (AppStyle) -> Void = { _ in },
        onThemeColorChange: @escaping (ThemeColor) -> Void = { ThemeColor.current = $0 },
        onColorSchemeApply: @escaping (ColorSchemeChoice) -> Void = { $0.apply() },
        onPersonaPaletteApply: @escaping (PersonaPalette?) -> Void = { palette in
            if PersonaPalette.current != palette { PersonaPalette.current = palette }
        }
    ) {
        self.style = style
        self.themeColor = themeColor
        self.textSize = textSize
        self.colorScheme = colorScheme
        self.appIcon = appIcon
        self.defaults = defaults
        self.onStyleChange = onStyleChange
        self.onThemeColorChange = onThemeColorChange
        self.onColorSchemeApply = onColorSchemeApply
        self.onPersonaPaletteApply = onPersonaPaletteApply
    }

    /// Computes the `Look` key used by `RootView`.
    func look(persona: Persona, extensionPalette: @autoclosure () -> ExtensionThemePalette?) -> Look {
        Look(
            style: style,
            color: themeColor,
            palette: persona.palette,
            extensionPalette: themeColor == .extensionTheme ? extensionPalette() : nil
        )
    }

    /// The accent the built-in persona is drawn in: the Theme Color with no persona override colors.
    var builtinAccent: Color {
        themeColor.colors(style: style, persona: nil).accent
    }

    /// Pushes the active persona's palette into the shared style spec before `RootView` builds with it.
    func applyPersonaPalette(_ palette: PersonaPalette?) {
        onPersonaPaletteApply(palette)
    }

    /// Mirrors the avatar's icon choice on the home screen for the active light/dark scheme.
    func followAppIcon(isDemo: Bool, personaIcon: AppIconChoice?) {
        let choice = isDemo ? AppIconChoice.standard : personaIcon
        Task { await appIcon.follow(choice, scheme: colorScheme) }
    }
}
