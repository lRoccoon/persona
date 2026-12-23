import Foundation
import Testing
@testable import Persona

/// Health as a place of its own (#24916, docs/apple/ios.md「Tab Bar layout」): its card opens it inside More, which
/// means the route is handed to More's stack and taken once, the place is left as its first message goes, and the
/// picks the two composers write are one set.
@MainActor
struct HealthPlaceRoutingTests {
    @Test func aRouteForMoreBringsMoreUpAndIsTakenOnce() {
        let shell = ShellState()
        shell.tabBar = true
        shell.openInMore(.health)
        #expect(shell.moreShown, "More did not come up for the page routed into it")
        #expect(shell.takeMoreRoute() == .health)
        #expect(shell.takeMoreRoute() == nil, "the next More built would have opened the page again")
    }

    @Test func aRouteAskedForTwiceOpensTwice() {
        let shell = ShellState()
        shell.tabBar = true
        shell.openInMore(.health)
        _ = shell.takeMoreRoute()
        shell.openInMore(.health)
        #expect(shell.takeMoreRoute() == .health, "asking again left the stack where it was")
    }

    @Test func handingTheFirstMessageOverLeavesMoreAtItsCards() {
        let shell = ShellState()
        shell.tabBar = true
        shell.openInMore(.health)
        _ = shell.takeMoreRoute()
        shell.moreDepth = 1 // Health is on More's stack
        let backs = shell.moreBackToRoot
        shell.leaveMoreToRoot()
        #expect(!shell.moreShown, "the conversation comes up on the Assistant page, not under More")
        #expect(shell.moreBackToRoot == backs + 1, "More, chosen again, would have been back on the page that was left")
    }

    @Test func leavingMoreFromItsCardsPopsNothing() {
        let shell = ShellState()
        shell.moreShown = true
        shell.moreDepth = 0
        let backs = shell.moreBackToRoot
        shell.leaveMoreToRoot()
        #expect(!shell.moreShown)
        #expect(shell.moreBackToRoot == backs, "nothing was pushed, so nothing had to be popped")
    }

    @Test func theAskCarriesTheMessageAndCountsTwice() {
        let shell = ShellState()
        shell.startInSpace(SpaceStartAsk(text: "how did I sleep", images: [], space: Session.healthSpace))
        #expect(shell.spaceStart?.ask.text == "how did I sleep")
        #expect(shell.spaceStart?.ask.space == Session.healthSpace)
        #expect(shell.spaceStart?.serial == 1)
        shell.startInSpace(SpaceStartAsk(text: "how did I sleep", images: [], space: Session.healthSpace))
        #expect(shell.spaceStart?.serial == 2, "the same message sent again has to count as a second ask")
    }

    /// One manager: Health starts on Persona's own pick, so a launcher picked on either page is the one it starts on.
    @Test func oneManagerGivesHealthPersonasOwnPick() {
        let picks = AssistantStarterPicks()
        picks.healthLauncherBinding(multi: false).wrappedValue = "codex"
        #expect(picks.launcher == "codex")
        #expect(picks.healthLauncher == nil)
        #expect(picks.healthLauncherBinding(multi: false).wrappedValue == "codex")
    }

    /// Several managers: Health keeps a pick of its own, and Persona's page is left as it was.
    @Test func severalManagersGiveHealthItsOwnPick() {
        let picks = AssistantStarterPicks()
        picks.launcher = "claude"
        picks.healthLauncherBinding(multi: true).wrappedValue = "codex"
        #expect(picks.healthLauncher == "codex")
        #expect(picks.launcher == "claude")
        picks.healthModelBinding(multi: true).wrappedValue = "opus"
        #expect(picks.healthModel == "opus")
        #expect(picks.model == nil)
    }

    /// The effort is one slot: it belongs to the page it was picked on, and every other page's composer reads "".
    @Test func theEffortBelongsToThePageItWasPickedOn() {
        let picks = AssistantStarterPicks()
        picks.effortBinding(in: Session.healthSpace).wrappedValue = "high"
        #expect(picks.effortBinding(in: Session.healthSpace).wrappedValue == "high")
        #expect(picks.effortBinding(in: nil).wrappedValue == "", "Persona's own composer took Health's pick")
        picks.effortBinding(in: nil).wrappedValue = "low"
        #expect(picks.effortBinding(in: Session.healthSpace).wrappedValue == "", "the pick moved to the page that made it")
        picks.effortBinding(in: nil).wrappedValue = ""
        #expect(picks.effort == nil, "cleared on its own page, the slot is free")
    }

    @Test func clearingAnotherPagesEffortLeavesItAlone() {
        let picks = AssistantStarterPicks()
        picks.effortBinding(in: Session.healthSpace).wrappedValue = "high"
        picks.effortBinding(in: nil).wrappedValue = ""
        #expect(picks.effort?.value == "high", "another page's empty composer cleared Health's pick")
    }

    /// Tapping a past Health conversation from More while `selectedTab` is already `.assistant` must still leave More
    /// and switch the Tab Bar selection back to Assistant (#39284).
    @Test func openingAPastHealthConversationFromMoreLeavesMoreAndShowsAssistant() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.openInMore(.health)
        _ = shell.takeMoreRoute()
        shell.moreDepth = 1
        #expect(shell.moreShown && ShellTabChoice(shell) == .more)
        #expect(model.selectedTab == .assistant)

        let key = SessionKey(machineID: "box", sessionID: "health-history-1")
        model.openAssistantConversation(key)
        #expect(!shell.moreShown, "tapping a past Health conversation stayed stuck on More")
        #expect(shell.pinShown == nil)
        #expect(shell.page == 0 && ShellTabChoice(shell) == .page(0))
        #expect(model.selectedTab == .assistant)
        #expect(model.assistantCurrent == key)
    }

    /// Tapping a past Health conversation from a pinned Health tab while `selectedTab` is already `.assistant` must
    /// leave the pin and show Assistant (#39284).
    @Test func openingAPastHealthConversationFromPinnedHealthLeavesThePin() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.setPins(["health"])
        shell.showPin("health")
        #expect(shell.pinShown == "health" && ShellTabChoice(shell) == .pin("health"))
        #expect(model.selectedTab == .assistant)

        let key = SessionKey(machineID: "box", sessionID: "health-history-2")
        model.openAssistantConversation(key)
        #expect(shell.pinShown == nil, "tapping a past Health conversation stayed stuck on the pinned Health tab")
        #expect(!shell.moreShown)
        #expect(shell.page == 0 && ShellTabChoice(shell) == .page(0))
        #expect(model.assistantCurrent == key)
    }

    /// In the Separate layout, More can still cover Assistant as an overlay; opening a past Health conversation leaves it (#39284).
    @Test func openingAPastHealthConversationFromSeparateMoreOverlayLeavesMore() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.tabBar = false
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.showMore()
        #expect(shell.moreShown)

        let key = SessionKey(machineID: "box", sessionID: "health-history-3")
        model.openAssistantConversation(key)
        #expect(!shell.moreShown, "opening a past Health conversation left More covering Assistant")
        #expect(shell.page == 0)
        #expect(model.assistantCurrent == key)
    }
}
