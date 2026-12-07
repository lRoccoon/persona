import SwiftUI

/// Health's home as a place of the shell (#24916, `ShellRoute.health`), so its card opens inside More and keeps the
/// tab bar, as every other card does. Before this it was the one card that stepped out of More: Health had no route,
/// only the Assistant page's `navigationDestination`, so the card had to leave More and push the page over the
/// conversation instead (#24480, batch 1).
///
/// The page itself is the `health` module's (`ModuleSlot.shellPlaces`, #14278); this draws nothing of its own. What it
/// gives the module is the context a new conversation needs:
///
/// - **the picks** from this window's `AssistantStarterPicks`, the set the Assistant page's composer writes too, so a
///   launcher picked here is the launcher the conversation starts on;
/// - **the start handed to the Assistant page** (`ShellState.startInSpace`), which owns it: it draws the message
///   coming, holds the one start under way, and keeps a first message that did not start (`AssistantView.start`).
///   This place is left as the message goes, the way Health's page was popped before.
struct HealthPlacePage: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shell) private var shell
    @Environment(AssistantStarterPicks.self) private var windowPicks: AssistantStarterPicks?
    /// A page built outside `RootView` (a test, a preview) keeps picks of its own rather than finding none.
    @State private var ownPicks = AssistantStarterPicks()
    @State private var failedStart = FailedStart.shared
    /// Permission mode for new conversations ("" = the launcher's own), as the Assistant page remembers it.
    @StoredValue("assistant.newMode") private var starterMode = ""

    private var picks: AssistantStarterPicks { windowPicks ?? ownPicks }
    private var page: ModuleShellPlace? { Modules.registry.shellPage(id: SidebarRoute.healthPage) }
    private var failed: FailedStart.Message? { failedStart.own(space: Session.healthSpace) }

    var body: some View {
        if let page {
            let multi = model.managerRoster?.isMulti == true
            page.page(PersonaHostApp.ShellContext(
                disabled: shell?.starting == true || failed != nil,
                launcher: picks.healthLauncherBinding(multi: multi),
                launcherModel: picks.healthModelBinding(multi: multi),
                mode: $starterMode,
                effort: picks.effortBinding(in: Session.healthSpace),
                send: { text, images in hand(SpaceStartAsk(text: text, images: images, space: Session.healthSpace)) },
                failed: failed,
                resend: { if let m = failed { hand(SpaceStartAsk(text: m.text, images: m.images, space: Session.healthSpace, resending: m)) } },
                delete: { deleteFailedStart(failed, in: model) }))
        } else {
            // The health module went off while its page was open (Settings, or another device's change).
            EmptyStateView(symbol: Theme.Icon.health, title: String(localized: "Health"),
                           message: String(localized: "Health is switched off."))
        }
    }

    /// Hands the first message to the Assistant page and goes there, leaving More at its cards: the conversation comes
    /// up where every new one does.
    private func hand(_ ask: SpaceStartAsk) {
        guard let shell else { return }
        shell.leaveMoreToRoot()
        shell.select(0, animated: false)
        shell.startInSpace(ask)
    }
}

/// Delete on a first message that did not start, wherever the page drawing it is (#4626): it goes, and Undo puts it
/// back on that page. Shared by the Assistant page and a space's own place, which both draw one.
@MainActor func deleteFailedStart(_ m: FailedStart.Message?, in model: AppModel, store: FailedStart = .shared) {
    model.readiness.failure = nil
    guard let m else { return }
    withAnimation(Theme.Motion.standard) { store.clear { $0 == m } }
    model.toast = .messageDeleted {
        withAnimation(Theme.Motion.standard) { store.fail(m) }
    }
}
