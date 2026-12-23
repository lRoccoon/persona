import Foundation
import Testing
@testable import Persona

/// The shell's one source of the page in front (docs/apple/shell.md): `select` and `route` change it at once and the strip
/// and the app's tab follow; the strip's `slide` is idempotent and a slide not started yet is replaced. And the status
/// row (`ShellNotices`): only the link's state (the toasts float), waiting for a finger unless urgent.
@MainActor
struct ShellStateTests {
    @Test func selectMovesThePageTheStripAndTheTab() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.select(1)
        #expect(shell.page == 1)
        #expect(model.selectedTab == .chats)
        #expect(shell.agentsBuilt)
        shell.select(0)
        #expect(shell.page == 0)
        #expect(model.selectedTab == .assistant)
    }

    @Test func aTabSetAnywhereIsRoutedAsItIsSet() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        model.selectedTab = .chats // a notification, Hand to Agent…
        #expect(shell.page == 1, "the shell did not take the tab as it was set")
        model.selectedTab = .mail // the inbox lands on Assistant
        #expect(shell.page == 0)
        #expect(model.selectedTab == .assistant)
        #expect(shell.request?.page == .inbox)
        shell.select(1)
        model.selectedTab = .settings // Settings is a sheet over the page in front
        #expect(model.shellSettings)
        #expect(shell.page == 1)
        #expect(model.selectedTab == .chats)
    }

    /// A tap on a push or a Live Activity row while the Settings sheet is up: the sheet goes and the chat shows (#3818).
    @Test func openingASessionClosesTheSettingsSheet() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        model.selectedTab = .settings
        #expect(model.shellSettings)
        let key = SessionKey(machineID: "m", sessionID: "s")
        model.open(key)
        #expect(!model.shellSettings)
        #expect(shell.page == 1 && model.selectedTab == .chats)
        #expect(model.openChat == key)
    }

    /// A tap on an Agent's notification while the drawer is out: the drawer goes, or it would cover the chat (#3114).
    @Test func openingAnAgentsChatClosesTheDrawer() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.drawer.progress = 1
        #expect(shell.drawer.isOpen)
        let key = SessionKey(machineID: "m", sessionID: "s")
        model.open(key)
        #expect(!shell.drawer.isOpen)
        #expect(shell.page == 1 && model.openChat == key)
    }

    @Test func aDetachedShellNoLongerRoutes() {
        let model = AppModel()
        let shell = ShellState()
        shell.attach(to: model)
        shell.detach(from: model)
        let page = shell.page
        model.selectedTab = page == 0 ? .chats : .assistant
        #expect(shell.page == page)
    }

    @Test func onlyThePageInFrontIsBuiltAtLaunch() {
        let onAgents = ShellState(page: 1)
        #expect(onAgents.page == 1 && onAgents.pager.page == 1)
        #expect(onAgents.agentsBuilt && !onAgents.assistantBuilt, "助手 built behind Agents at launch")
        onAgents.select(0)
        #expect(onAgents.assistantBuilt)
        let onAssistant = ShellState()
        #expect(onAssistant.assistantBuilt && !onAssistant.agentsBuilt)
        let dragged = ShellState(page: 1)
        dragged.pager.dragBegan() // the page behind comes in under the finger
        #expect(dragged.assistantBuilt)
    }

    @Test func aPagerCanReceiveADragAfterItsShellIsReleased() throws {
        let model = AppModel()
        model.selectedTab = .assistant
        var shell: ShellState? = ShellState()
        shell?.attach(to: model)
        weak var releasedShell = shell
        let pager = try #require(shell?.pager)
        shell = nil
        try #require(releasedShell == nil)

        pager.dragBegan()
        pager.letGo(velocity: -600)

        #expect(pager.page == 1)
        #expect(model.selectedTab == .assistant)
    }

    @Test func aSlideNotStartedYetIsReplaced() {
        let pager = ShellPager()
        pager.slide(to: 1) // starts on the next turn
        #expect(pager.moving)
        pager.slide(to: 0) // tapped back before it started: nothing to slide
        #expect(!pager.moving)
        #expect(pager.position == 0)
    }

    @Test func theSameSlideTwiceIsOne() {
        let pager = ShellPager()
        pager.slide(to: 1, animated: false)
        #expect(pager.position == 1)
        pager.slide(to: 1)
        #expect(!pager.moving, "a slide to where the strip rests started moving")
    }

    @Test func theStripComingToRestUnderAFingerKeepsTheMovingBar() {
        let pager = ShellPager()
        pager.fingers(down: true)
        pager.slide(to: 1)
        pager.slide(to: 0) // at rest again at once, the finger still down
        #expect(!pager.moving)
        #expect(pager.lingering, "the moving bar went from under the finger")
        pager.fingers(down: false)
        #expect(!pager.lingering, "the moving bar stayed after the finger let go")
        pager.slide(to: 1)
        pager.slide(to: 0)
        #expect(!pager.lingering, "the moving bar stayed with no finger down")
    }

    @Test func recoveryAtTheStartingPageKeepsTheMovingBarUntilLetGo() {
        let pager = ShellPager()
        pager.fingers(down: true)
        pager.dragBegan()
        pager.fingers(down: false)
        pager.fingers(down: true)
        #expect(!pager.moving)
        #expect(pager.lingering, "cancelling at the drag's start removed the switch under the new finger")
        pager.fingers(down: false)
        #expect(!pager.lingering)
    }

    @Test func anInterruptedDragSettlesBackWithoutCancellingAnOrdinaryRelease() async {
        let pager = ShellPager()
        pager.width = 402
        pager.fingers(down: true)
        pager.dragBegan()
        pager.drag(-120)
        #expect(pager.moving)
        pager.fingers(down: false)
        pager.fingers(down: true) // the next tap arrives while the abandoned drag is still held
        pager.fingers(down: false)
        let deadline = Date().addingTimeInterval(2)
        while pager.moving && Date() < deadline { try? await Task.sleep(for: .milliseconds(5)) }
        #expect(!pager.moving && pager.position == 0)

        pager.fingers(down: true)
        pager.dragBegan()
        pager.drag(-240)
        pager.letGo(velocity: 0)
        pager.fingers(down: false)
        #expect(pager.position == 1, "an ordinary release keeps its own target")
        let released = Date().addingTimeInterval(2)
        while pager.moving && Date() < released { try? await Task.sleep(for: .milliseconds(5)) }
        #expect(!pager.moving && pager.position == 1)
    }

    @Test func aLateCancelDoesNotUndoANewerSlide() {
        let pager = ShellPager()
        pager.dragBegan()
        var selections: [Int] = []
        pager.settled = { selections.append($0) }
        pager.slide(to: 1, animated: false)
        pager.cancel()
        #expect(selections.isEmpty)
        #expect(pager.position == 1 && !pager.moving)
    }

    /// A toast is the result of something just done: it floats (`ToastWindow`) and brings no link state (#1053).
    @Test func aToastLeavesTheRowAlone() {
        let model = AppModel()
        let shell = ShellState()
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        let toast = Toast("已归档", style: .success)
        model.toast = toast
        #expect(model.toast == toast, "the toast is the model's to show, not taken into the row")
        #expect(shell.notices.shown == nil && shell.notices.opened == 0)
    }

    /// The link's state floats and moves nothing (#413), so it shows and goes at once, a finger down or not.
    @Test func theLinkShowsAndGoesAtOnce() {
        let n = ShellNotices()
        n.linkChanged(.connecting)
        #expect(n.shown == .link(.connecting) && n.opened == 1)
        n.linkChanged(.waitingForNetwork)
        #expect(n.shown == .link(.waitingForNetwork) && n.opened == 1, "one state to another is not a new opening")
        n.linkChanged(.online)
        #expect(n.shown == nil && n.folded == 1)
        n.linkChanged(.online)
        #expect(n.folded == 1)
    }

    /// A title in front that says the link itself (an agent's chat, Inbox, Machines) keeps the pill away: Connecting…
    /// showed twice, in the chat's title and in the pill just under it.
    @Test func aTitleSayingTheLinkKeepsThePillAway() {
        let n = ShellNotices()
        n.linkChanged(.connecting)
        #expect(n.pill == .connecting)
        n.titleShowsLink(true)
        #expect(n.pill == nil, "the pill said it again under the chat's title")
        #expect(n.shown == .link(.connecting), "the link's state itself is unchanged")
        n.titleShowsLink(true)
        n.titleShowsLink(false)
        #expect(n.pill == nil, "another title in front still says it")
        n.titleShowsLink(false)
        #expect(n.pill == .connecting, "back on a page whose title does not say it: the pill again")
        n.titleShowsLink(false)
        n.titleShowsLink(true)
        #expect(n.pill == nil, "an extra goodbye does not leave the count below zero")
        n.titleShowsLink(false)
        n.linkChanged(.online)
        #expect(n.pill == nil)
    }
}

/// The strip is ordered the way the navigation reads (#24480): a place's slot on the strip decides which way a tap
/// slides and which way a drag goes. The Separate layout's switch reads Assistant | Agents and, since the owner's order
/// of 2026-12-08 (#25980), the Tab Bar layout's bar reads Assistant · Agents · Messages · More, so both layouts give a
/// page the slot of its number; More has a slot of its own after the last page, in the Tab Bar layout only.
@MainActor
struct ShellStripOrderTests {
    @Test func theStripKeepsTheSwitchsOrderWithoutTheBar() {
        let shell = ShellState(pageCount: 3)
        for page in 0..<3 { #expect(shell.slot(for: page) == page) }
        for slot in 0..<3 { #expect(shell.page(atSlot: slot) == slot) }
    }

    @Test func theBarReadsAssistantThenAgentsThenMore() {
        #expect(ShellTabBar.Item.places(messages: false) == [.assistant, .agents, .more])
        #expect(ShellTabBar.Item.places(messages: true) == [.assistant, .agents, .messages, .more],
                "Messages sits where the pinned pages go, between Agents and More")
        let shell = ShellState(pageCount: 3)
        shell.tabBar = true
        #expect(shell.slot(for: 0) == 0, "Assistant is the leftmost place on the bar")
        #expect(shell.slot(for: 1) == 1, "Agents sits beside it")
        #expect(shell.slot(for: 2) == 2, "Messages comes after Agents")
        // Slot and page say the same thing from either side, so a drag that settles lands on the place it stopped at.
        for page in 0..<3 { #expect(shell.page(atSlot: shell.slot(for: page)) == page) }
    }

    @Test func theStripSlidesToThePlacesSlot() {
        let shell = ShellState(pageCount: 3)
        shell.tabBar = true
        shell.select(1, animated: false)
        #expect(shell.page == 1)
        #expect(shell.pager.page == 1, "Agents is to the right of Assistant on the bar, so it comes in from the right")
        shell.select(0, animated: false)
        #expect(shell.pager.page == 0)
        shell.select(2, animated: false)
        #expect(shell.pager.page == 2)
    }

    @Test func theLayoutLeavesThePlaceInFrontWhereItWas() {
        let shell = ShellState(pageCount: 3)
        shell.select(1, animated: false)
        #expect(shell.pager.page == 1, "Agents is to the right on the switch")
        shell.tabBar = true
        #expect(shell.page == 1, "the place in front does not change with the layout")
        #expect(shell.pager.page == 1, "and both layouts put it in the same slot")
        shell.tabBar = false
        #expect(shell.pager.page == 1)
    }

    /// The direction, as numbers: a drag to the left across the conversation settles on Agents, beside it on the bar,
    /// and one to the right comes back — the habit of the old Assistant | Agents switch (#25980).
    @Test func aDragToTheLeftOfTheConversationSettlesOnAgents() {
        let model = AppModel()
        let shell = ShellState(pageCount: 3)
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.select(0, animated: false)
        shell.pager.dragBegan()
        shell.pager.letGo(velocity: -600) // to the left: the slot to the right, where Agents rests
        #expect(shell.page == 1, "a drag to the left off the conversation went to the place the bar puts after it")
        #expect(model.selectedTab == .chats)
        shell.pager.dragBegan()
        shell.pager.letGo(velocity: 600) // and back
        #expect(shell.page == 0)
        #expect(model.selectedTab == .assistant)
    }

    // MARK: More as the last place of the strip (#25697)

    @Test func moreIsTheSlotAfterTheLastPlaceOnTheBarAndNowhereElse() {
        let shell = ShellState(pageCount: 2)
        #expect(shell.moreSlot == nil, "the Separate layout has no More place")
        #expect(shell.slotCount == 2)
        shell.tabBar = true
        #expect(shell.moreSlot == 2, "Assistant · Agents · More")
        #expect(shell.slotCount == 3)
        shell.setPageCount(3)
        #expect(shell.moreSlot == 3, "Messages takes the slot before it")
        #expect(shell.slotCount == 4)
    }

    @Test func choosingMoreSlidesTheStripToItsSlot() async {
        let shell = ShellState(pageCount: 2)
        shell.tabBar = true
        shell.select(1, animated: false)
        #expect(shell.pager.page == 1, "Agents sits beside Assistant on the bar")
        shell.showMore()
        #expect(shell.moreShown)
        await nextMainQueueTurn()
        #expect(shell.pager.page == 2, "More rests to the right of the Agents page, as the bar reads")
        shell.leaveMore()
        #expect(!shell.moreShown)
        // The same turn again: whether this slide settles at once depends on the strip still moving, and the first
        // slide's animation may already have come to rest by now (#25901).
        await nextMainQueueTurn()
        #expect(shell.pager.page == 1, "and comes off it back to the place the strip was on")
    }

    /// The direction, as a number: a drag to the left from the Agents page settles on More, and one to the right on
    /// More comes back to Agents. The bar reads Assistant · Agents · More and the strip goes the same way.
    @Test func aDragToTheLeftOfAgentsSettlesOnMore() {
        let model = AppModel()
        let shell = ShellState(pageCount: 2)
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.select(1, animated: false)
        shell.pager.dragBegan()
        shell.pager.letGo(velocity: -600) // to the left: the slot to the right, where More rests
        #expect(shell.moreShown, "a drag to the left off Agents goes to More")
        #expect(shell.pager.page == 2)

        shell.pager.dragBegan()
        shell.pager.letGo(velocity: 600) // and back
        #expect(!shell.moreShown)
        #expect(shell.page == 1, "Agents is in front again")
        #expect(shell.pager.page == 1)
    }

    @Test func theLeftmostPlaceStillHasNothingToItsLeft() {
        let shell = ShellState(pageCount: 2)
        shell.tabBar = true
        shell.select(0, animated: false)
        #expect(shell.pager.page == 0)
        shell.pager.dragBegan()
        shell.pager.letGo(velocity: 600)
        #expect(shell.page == 0, "the conversation, now the leftmost place, stays put")
        #expect(!shell.moreShown)
    }

    @Test func theStripKeepsMoreInFrontWhenTheLayoutChangesUnderIt() async {
        let shell = ShellState(pageCount: 2)
        shell.tabBar = true
        shell.showMore()
        await nextMainQueueTurn()
        #expect(shell.pager.page == 2)
        shell.tabBar = false
        #expect(shell.pager.page == 0, "no More place in the Separate layout: the strip rests on the page in front")
        shell.tabBar = true
        #expect(shell.pager.page == 2, "and goes back to it when the bar comes back")
    }

    // MARK: The pages pinned to the bar (#24480's third batch)

    /// Assistant · Agents · the pins · More: each pin has a slot of its own between the last page and More.
    @Test func thePinsLieBetweenTheLastPlaceAndMore() {
        let shell = ShellState(pageCount: 2)
        shell.tabBar = true
        shell.setPins(["inbox", "kb"])
        #expect(shell.pinSlot(of: "inbox") == 2)
        #expect(shell.pinSlot(of: "kb") == 3)
        #expect(shell.moreSlot == 4, "More stays the far end")
        #expect(shell.slotCount == 5)
        #expect(shell.pin(atSlot: 3) == "kb")
        #expect(shell.pin(atSlot: 1) == nil, "Agents' slot is a page's")
        shell.tabBar = false
        #expect(shell.slotCount == 2, "the Separate layout has no pins")
        #expect(shell.pinSlot(of: "inbox") == nil)
    }

    /// The direction as numbers: a drag to the left off Agents settles on the first pin, and on to the next, then More.
    @Test func aDragToTheLeftOfAgentsSettlesOnTheFirstPin() {
        let model = AppModel()
        let shell = ShellState(pageCount: 2)
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.setPins(["inbox", "kb"])
        shell.select(1, animated: false)
        shell.pager.dragBegan()
        shell.pager.letGo(velocity: -600)
        #expect(shell.pinShown == "inbox", "a drag to the left off Agents goes to the first pin")
        #expect(!shell.moreShown)
        shell.pager.dragBegan()
        shell.pager.letGo(velocity: -600)
        #expect(shell.pinShown == "kb")
        shell.pager.dragBegan()
        shell.pager.letGo(velocity: -600)
        #expect(shell.moreShown && shell.pinShown == nil, "and the last pin to More")
        shell.pager.dragBegan()
        shell.pager.letGo(velocity: 600)
        #expect(shell.pinShown == "kb", "a drag to the right on More comes back to the last pin")
    }

    /// Choosing a place takes the pin out of front; a pin taken off while in front hands it back to the page under it.
    @Test func aPinLeavesTheFrontWhenAPlaceIsChosenOrItIsUnpinned() async {
        let shell = ShellState(pageCount: 2)
        shell.tabBar = true
        shell.setPins(["inbox"])
        shell.showPin("inbox")
        #expect(shell.pinShown == "inbox")
        await nextMainQueueTurn()
        #expect(shell.pager.page == 2)
        shell.select(0, animated: false)
        #expect(shell.pinShown == nil)
        #expect(shell.pager.page == 0)
        shell.showPin("inbox")
        shell.setPins([])
        #expect(shell.pinShown == nil, "unpinned while in front")
        #expect(shell.moreSlot == 2, "More moves back next to Agents")
    }

    /// The system tab bar's choice is the shell's front and back (#26754): a page, a pin or More chosen on the bar puts
    /// it in front, and what the shell has in front (a route, the drawer) is what the bar shows chosen.
    @Test func theSystemTabsChooseWhatTheShellHasInFront() {
        let shell = ShellState(pageCount: 2)
        shell.tabBar = true
        shell.setPins(["inbox"])
        #expect(ShellTabChoice(shell) == .page(0), "the Assistant conversation first")
        ShellTabChoice.page(1).apply(to: shell)
        #expect(shell.page == 1 && ShellTabChoice(shell) == .page(1))
        ShellTabChoice.pin("inbox").apply(to: shell)
        #expect(shell.pinShown == "inbox" && ShellTabChoice(shell) == .pin("inbox"))
        ShellTabChoice.more.apply(to: shell)
        #expect(shell.moreShown && shell.pinShown == nil && ShellTabChoice(shell) == .more)
        ShellTabChoice.page(0).apply(to: shell)
        #expect(!shell.moreShown && shell.page == 0 && ShellTabChoice(shell) == .page(0), "a page leaves More")
        shell.showMore()
        shell.setPins([])
        #expect(ShellTabChoice(shell) == .more, "More stays chosen as the pins change")
    }

    /// Opening an Agent chat from More or a pinned tab while `selectedTab` is already `.chats` still routes back to
    /// Agents (#39284), while re-assigning an uncovered tab does not invoke `TabRouter.route(_:in:)` again.
    @Test func sameTabRoutingLeavesMoreAndPinsWithoutRetriggeringUncoveredTabs() {
        let model = AppModel()
        model.selectedTab = .chats
        let shell = ShellState(pageCount: 2)
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.setPins(["inbox"])

        shell.showMore()
        #expect(shell.isCoveringTab && shell.moreShown)
        let agent = SessionKey(machineID: "box", sessionID: "agent-1")
        model.open(agent)
        #expect(!shell.moreShown && !shell.isCoveringTab && shell.page == 1 && ShellTabChoice(shell) == .page(1))
        #expect(model.openChat == agent)

        shell.showPin("inbox")
        #expect(shell.isCoveringTab && shell.pinShown == "inbox")
        model.open(agent)
        #expect(shell.pinShown == nil && !shell.isCoveringTab && shell.page == 1 && ShellTabChoice(shell) == .page(1))

        shell.detach(from: model)
        final class SpyRouter: TabRouter {
            var isCoveringTab = false
            var routed: [AppTab] = []
            func route(_ tab: AppTab, in model: AppModel) { routed.append(tab) }
            func show(_ page: ShellPage) {}
        }
        let spy = SpyRouter()
        model.tabRouter = spy
        defer { if model.tabRouter === spy { model.tabRouter = nil } }

        model.selectedTab = .chats
        #expect(spy.routed.isEmpty, "same-tab assignment without a covering surface must not re-route")
        spy.isCoveringTab = true
        model.selectedTab = .chats
        #expect(spy.routed == [.chats], "same-tab assignment while covering a tab must route back")
    }

    /// A slide the bar asks for is animated, so the strip stands beside its target one turn of the main queue before
    /// it settles there (`ShellPager.slide`). FIFO behind that turn, rather than a timing sleep.
    private func nextMainQueueTurn() async {
        await withCheckedContinuation { continuation in
            DispatchQueue.main.async { continuation.resume() }
        }
    }
}
