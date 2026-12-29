import SwiftUI
import Testing
@testable import Persona

/// How far the Agents header is folded and whether it is moving (`ChatChrome`, #21246). The screenshot banner is drawn
/// only while the header is at rest: folding fades the bar's hosting view as a whole, and the banner under it showed
/// through on screen. Moving: between the ends under the finger, or from the start of an animated fold until it is done
/// (on screen that end is checked in `ScreenshotBannerUITests.testAgentChatKeepsItsWorkflowSection`, which needs the
/// banner on the folded and the reopened bar).
@MainActor struct ChatChromeTests {
    private func chrome() -> ChatChrome {
        let chrome = ChatChrome()
        chrome.height = 200
        return chrome
    }

    @Test func followingTheFingerMovesOnlyBetweenTheEnds() {
        let chrome = chrome()
        #expect(!chrome.moving)
        chrome.fold(to: 30)
        #expect(chrome.collapse == 30)
        #expect(chrome.moving)
        chrome.fold(to: chrome.maxCollapse)
        #expect(!chrome.moving, "folded: at rest")
        chrome.fold(to: 10)
        #expect(chrome.moving)
        chrome.fold(to: 0)
        #expect(chrome.collapse == 0)
        #expect(!chrome.moving, "open: at rest")
    }

    /// Up to a second for an animation's completion. With no view on screen nothing animates and SwiftUI may end the
    /// animation at once; on screen it ends with the motion (`ScreenshotBannerUITests` checks that end).
    private func settled(_ chrome: ChatChrome) async -> Bool {
        for _ in 0..<40 where chrome.moving { try? await Task.sleep(for: .milliseconds(25)) }
        return !chrome.moving
    }

    @Test func anAnimatedFoldEndsAtRest() async {
        let chrome = chrome()
        chrome.fold(to: chrome.maxCollapse, animation: .smooth(duration: 0.05))
        #expect(chrome.collapse == chrome.maxCollapse)
        #expect(await settled(chrome), "at rest once its animation is done")
        chrome.fold(to: 0, animation: .smooth(duration: 0.05))
        #expect(await settled(chrome))
    }

    @Test func anEarlierAnimationDoesNotEndALaterMove() async {
        let chrome = chrome()
        chrome.fold(to: chrome.maxCollapse, animation: .smooth(duration: 0.05))
        chrome.fold(to: 30) // the finger takes over before it is done
        try? await Task.sleep(for: .milliseconds(300))
        #expect(chrome.moving, "the animation's completion ended the finger's move")
    }

    @Test func foldingToWhereItIsChangesNothing() {
        let open = chrome()
        open.fold(to: 0, animation: .smooth)
        #expect(!open.moving, "an animation with nothing to do must not leave it moving")
        let half = chrome()
        half.fold(to: 30)
        half.fold(to: 30, animation: .smooth)
        #expect(half.moving)
        #expect(half.collapse == 30)
    }

    /// On the open iPhone Duo upright the header's bar shares the status bar's row (`StatusBarRow`): folded, nothing of it
    /// is under the safe area's top, and the page leaves it no room. Without a lift the slim bar keeps its height.
    @Test func besideTheStatusBarTheFoldedHeaderTakesNoRoom() {
        let plain = chrome()
        plain.fold(to: plain.maxCollapse)
        #expect(plain.shownHeight == ChatChrome.compactHeight && plain.settledHeight == ChatChrome.compactHeight)

        let lifted = ChatChrome()
        lifted.lift = 58
        lifted.height = 48 // the second row, under the clock
        #expect(lifted.shownHeight == 48)
        #expect(lifted.maxCollapse == 48)
        lifted.fold(to: lifted.maxCollapse)
        #expect(lifted.shownHeight == 0 && lifted.settledHeight == 0)

        let one = ChatChrome()
        one.lift = 58 // one row only: nothing is left to fold
        #expect(one.maxCollapse == 0 && one.shownHeight == 0)
    }

    @Test func maxCollapseAndSettledHeightAlwaysTargetSlimBar() {
        let unmeasured = ChatChrome()
        #expect(unmeasured.maxCollapse == 0)
        #expect(unmeasured.settledHeight == ChatChrome.compactHeight)

        let short = ChatChrome()
        short.height = ChatChrome.compactHeight - 4
        #expect(short.maxCollapse == 0)
        #expect(short.settledHeight == ChatChrome.compactHeight)

        let tall = ChatChrome()
        tall.height = ChatChrome.compactHeight + 64
        #expect(tall.maxCollapse == 64)
        #expect(tall.settledHeight == ChatChrome.compactHeight)
        tall.fold(to: tall.maxCollapse)
        #expect(tall.shownHeight == ChatChrome.compactHeight)

        let lifted = ChatChrome()
        lifted.lift = ChatChrome.compactHeight + 10
        lifted.height = 52
        #expect(lifted.slimHeight == 0)
        #expect(lifted.maxCollapse == 52)
        #expect(lifted.settledHeight == 0)
    }
}
