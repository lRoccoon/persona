import XCTest

/// The Tab Bar layout on an iPhone (#24480, docs/apple/ios.md「Tab Bar layout」): the places lie along the foot, Agents
/// first, then Assistant and More, with no Assistant | Agents switch over the chat; More is every page of the user's
/// navigation as cards, and the first screen offers the way back to the old navigation. Against
/// scripts/mock/mock_hub.py (PERSONA_MOCK_HUB), on an iPhone simulator. TEST_RUNNER_PERSONA_SHOTS=<dir> keeps screenshots.
final class TabBarLayoutTests: XCTestCase {
    private var app: XCUIApplication!
    private var hub = ""

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard UIDevice.current.userInterfaceIdiom == .phone else { throw XCTSkip("iPhone only") }
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        self.hub = hub
    }

    /// `-app.navigation tabs` pins the layout; `notice` leaves the first-screen notice unseen (nothing picked is what
    /// brings it, so the pin and the notice's own switch are set apart).
    /// `layout`: what `-app.navigation` is given, or nil to pass none. A launch argument lives in UserDefaults'
    /// argument domain, which outranks what the app writes, so a layout the launch pins cannot be changed while the
    /// app runs (`SidebarLayoutPhoneTests` says the same): a test of Switch Back passes none and lets nothing-picked
    /// be the Tab Bar, which a phone reads it as.
    @MainActor private func launch(_ extra: [String] = [], layout: String? = "tabs", noticeSeen: Bool = true) {
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        // "shell.tabs.noticeSeen" is TabBarNotice.seenKey; a UI test cannot see the app's own constant.
        app.launchArguments = ["-pairURL", pair, "-dev.openChat", ""]
            + (layout.map { ["-app.navigation", $0] } ?? [])
            + ["-shell.tabs.noticeSeen", noticeSeen ? "YES" : "NO"] + extra
        app.launchPinned(navigation: false)
    }

    @MainActor private func element(_ id: String) -> XCUIElement { app.descendants(matching: .any)[id].firstMatch }

    @MainActor private func shot(_ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try? app.screenshot().pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent("tab-bar-\(name).png"))
    }

    @MainActor private func settle() { usleep(1_500_000) }

    /// The bar holds the places in the owner's order, the chat has no switch, and each tab opens its own page.
    @MainActor func testThePlacesAreAlongTheFootAndEachOneOpens() {
        launch(["-tab", "assistant"])
        let bar = element("shell-tab-bar")
        XCTAssertTrue(bar.waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        // The bar stands clear of the home indicator and above the composer: moving it off one of them onto the other
        // is what each earlier try did, so both are held here.
        let screen = app.frame
        XCTAssertLessThanOrEqual(bar.frame.maxY, screen.maxY - 20,
                                 "the bar runs into the home indicator: bar \(bar.frame), screen \(screen)")
        // The composer by its own id: `app.textViews.firstMatch` found nothing here, so the check it was meant to make
        // never ran while the bar stood over the composer (12-07).
        let input = element("shell-composer-field")
        XCTAssertTrue(input.waitForExistence(timeout: 10), "no composer on the Assistant page:\n\(app.debugDescription)")
        XCTAssertGreaterThanOrEqual(bar.frame.minY, input.frame.maxY - 1,
                                    "the bar covers the composer: bar \(bar.frame), composer \(input.frame)")
        XCTAssertLessThanOrEqual(input.frame.maxY, screen.maxY,
                                 "the composer is off the screen's foot: composer \(input.frame), screen \(screen)")
        XCTAssertFalse(app.buttons["shell-agents"].firstMatch.exists, "the Assistant | Agents switch is still there")
        for id in ["shell-tab-agents", "shell-tab-assistant", "shell-tab-more"] {
            XCTAssertTrue(element(id).exists, "\(id) is not on the bar:\n\(app.debugDescription)")
        }
        // Agents first, then Assistant, then More (the owner, 12-06).
        let order = ["shell-tab-agents", "shell-tab-assistant", "shell-tab-more"].map { element($0).frame.minX }
        XCTAssertEqual(order, order.sorted(), "the places are out of order: \(order)")
        shot("assistant")

        element("shell-tab-agents").tap()
        settle()
        XCTAssertTrue(element("agents-top-bar").waitForExistence(timeout: 10), "Agents did not open:\n\(app.debugDescription)")
        shot("agents")

        element("shell-tab-more").tap()
        settle()
        XCTAssertTrue(element("more-page").waitForExistence(timeout: 10), "More did not open:\n\(app.debugDescription)")
        let inbox = element("more-card-inbox")
        XCTAssertTrue(inbox.exists, "the Inbox card is not on the page:\n\(app.debugDescription)")
        shot("more")

        // The card's tap lands on its own page, not on a row of the place under More (which once opened an Agent's
        // chat), and the page it opens keeps the bar and comes back with Back.
        // A touch at the card's own middle, not `inbox.tap()`: the pages under More are UIKit's navigation stacks,
        // which lie after More's own host in the window whatever SwiftUI's order says (`ShellPageSlide`), so XCUI
        // reads the card as not hittable. What has to hold is where a finger lands, which is what this taps.
        inbox.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
        settle()
        XCTAssertTrue(element("inbox.views").waitForExistence(timeout: 10),
                      "the Inbox card did not open the Inbox:\n\(app.debugDescription)")
        XCTAssertTrue(element("shell-tab-bar").exists, "a page opened from More lost the bar")
        shot("more-inbox")
    }

    /// Health opens inside More and keeps the bar, as every other card does (#24916). It used to be the one card that
    /// stepped out of More, because its home was only the Assistant page's `navigationDestination`.
    @MainActor func testTheHealthCardOpensInsideMoreAndKeepsTheBar() throws {
        launch(["-tab", "assistant"])
        XCTAssertTrue(element("shell-tab-more").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        element("shell-tab-more").tap()
        settle()
        XCTAssertTrue(element("more-page").waitForExistence(timeout: 10), "More did not open:\n\(app.debugDescription)")
        let health = element("more-card-health")
        try XCTSkipUnless(health.exists, "this build's navigation has no Health page")
        // A touch at the card's own middle, as the Inbox card above: XCUI reads the cards as not hittable.
        health.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
        settle()
        // Pushed as a place inside More's own stack: a place's root carries ☰ in Back's seat (`ShellPlaceRoot`), which
        // the Assistant page's own pushed pages do not, so this says where the page landed and not only that one came.
        XCTAssertTrue(element("shell-place-sidebar").waitForExistence(timeout: 10),
                      "Health did not open as a place of More's stack:\n\(app.debugDescription)")
        XCTAssertTrue(element("shell-tab-bar").exists, "the card that opened Health lost the bar")
        shot("more-health")
    }

    /// The first screen says where the navigation went, and switching back leaves the phone on the old switch.
    @MainActor func testTheNoticeSwitchesBackToTheOldNavigation() {
        launch(["-tab", "assistant"], layout: nil, noticeSeen: false)
        let notice = element("tabs-notice")
        XCTAssertTrue(notice.waitForExistence(timeout: 20), "no notice on the first screen:\n\(app.debugDescription)")
        shot("notice")

        element("tabs-notice-back").tap()
        settle()
        XCTAssertFalse(element("shell-tab-bar").exists, "the bar is still there after switching back:\n\(app.debugDescription)")
        XCTAssertTrue(app.buttons["shell-agents"].firstMatch.waitForExistence(timeout: 10),
                      "the old switch did not come back:\n\(app.debugDescription)")
        shot("switched-back")
    }
}
