import SwiftUI

/// What the composer has picked for the next new conversation: the launcher and model Persona's own page starts on,
/// Health's own pair where several managers are configured (#13500), and the effort picked on one page — the space it
/// was picked in, or nil for Persona's own.
///
/// It lives beside the pages rather than on one of them because the pages that pick are no longer the page that
/// starts. Health's home is a place of its own in the Tab Bar layout (#24916): it is pushed inside More, with its own
/// composer, while the start it asks for happens on the Assistant page, which draws the message coming. Both read one
/// set of picks here, so a launcher picked on either page is the launcher the conversation starts on.
///
/// **One per window**, held by `RootView`, not one for the app: the iPhone and iPad app declares
/// `UIApplicationSupportsMultipleScenes: false` and has a single window, but visionOS, which builds these same
/// sources, declares true, and two windows picking a launcher must not overwrite each other.
/// A page built outside `RootView` (a unit test, a preview, the debug hosting controller) finds none in the
/// environment and keeps a set of its own.
@MainActor @Observable final class AssistantStarterPicks {
    /// Persona's own page: the launcher the next conversation starts on; nil, the hub's setting.
    var launcher: String?
    /// The model picked under `launcher` (#11472); nil: its default entry, or nothing picked.
    var model: String?
    /// Health's own pick with several managers: its conversations are the default manager's, whichever manager the
    /// page shows. With one manager Health shares Persona's pick on purpose (`AssistantView.healthLauncherPick`).
    var healthLauncher: String?
    var healthModel: String?
    /// The effort picked for the next conversation and the page it was picked on (nil: Persona's own). One slot: a
    /// pick made on one page is not carried to another's composer.
    var effort: (space: String?, value: String)?

    var launcherBinding: Binding<String?> { Binding(get: { self.launcher }, set: { self.launcher = $0 }) }
    var modelBinding: Binding<String?> { Binding(get: { self.model }, set: { self.model = $0 }) }

    /// Health's launcher, and a domain space's, which shares it on purpose (#13500): every space runs on the default
    /// manager as Health does, so one pick serves them. Persona's own where a single manager is configured.
    func healthLauncherBinding(multi: Bool) -> Binding<String?> {
        multi ? Binding(get: { self.healthLauncher }, set: { self.healthLauncher = $0 }) : launcherBinding
    }

    func healthModelBinding(multi: Bool) -> Binding<String?> {
        multi ? Binding(get: { self.healthModel }, set: { self.healthModel = $0 }) : modelBinding
    }

    /// The effort for one page's composer: what was picked there, and "" on every other page.
    func effortBinding(in space: String?) -> Binding<String> {
        Binding(get: { self.effort?.space == space ? self.effort?.value ?? "" : "" }, set: { value in
            if value.isEmpty {
                if self.effort?.space == space { self.effort = nil }
            } else {
                self.effort = (space, value)
            }
        })
    }
}
