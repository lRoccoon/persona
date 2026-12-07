import XCTest

/// The drawer in the Tab Bar layout (#24480 batch 2, docs/apple/ios.md「Tab Bar layout」): over the chats it holds the
/// same places as the bar, in the same order, and the way to every chat sits on the chats' heading instead of in a row
/// under them. The pages are gone from it — they are More's cards. Against scripts/mock/mock_hub.py
/// (PERSONA_MOCK_HUB), on an iPhone simulator. TEST_RUNNER_PERSONA_SHOTS=<dir> keeps screenshots.
final class TabBarDrawerTests: XCTestCase {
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

    @MainActor private func launch(_ extra: [String] = []) {
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-dev.openChat", "", "-app.navigation", "tabs",
                               "-shell.tabs.noticeSeen", "YES"] + extra
        app.launchPinned(navigation: false)
    }

    @MainActor private func element(_ id: String) -> XCUIElement { app.descendants(matching: .any)[id].firstMatch }

    @MainActor private func shot(_ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try? app.screenshot().pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent("drawer-\(name).png"))
    }

    @MainActor private func openDrawer() {
        let menu = element("assistant-sidebar-button")
        XCTAssertTrue(menu.waitForExistence(timeout: 20), "no ☰ on the Assistant page:\n\(app.debugDescription)")
        menu.tap()
        usleep(1_500_000)
    }

    /// The drawer's places are the bar's, in the bar's order, with no page among them.
    @MainActor func testTheDrawerHoldsTheBarsPlacesOverTheChats() {
        launch(["-tab", "assistant"])
        openDrawer()
        for id in ["sidebar-place-agents", "sidebar-place-assistant", "sidebar-place-more"] {
            XCTAssertTrue(element(id).exists, "\(id) is not in the drawer:\n\(app.debugDescription)")
        }
        let order = ["sidebar-place-agents", "sidebar-place-assistant", "sidebar-place-more"].map { element($0).frame.minY }
        XCTAssertEqual(order, order.sorted(), "the places are out of order: \(order)")
        // The pages live under More now, so the drawer no longer lists them, and its Main Chat row is gone: Assistant
        // is the way back to that conversation.
        XCTAssertFalse(element("sidebar-inbox").exists, "the Inbox is still a row of the drawer")
        XCTAssertFalse(element("sidebar-machines").exists, "Resources is still a row of the drawer")
        XCTAssertFalse(element("sidebar-main").exists, "the Main Chat row is still in the drawer")
        // The drawer is the navigation while it is out: the bar would stand over its New Chat and Settings.
        XCTAssertFalse(element("shell-tab-bar").exists, "the bar is drawn over the open drawer")
        shot("places")
    }

    /// All sits on the chats' heading and opens every chat; the chats themselves are still there.
    @MainActor func testAllSitsOnTheChatsHeading() {
        launch(["-tab", "assistant"])
        openDrawer()
        let all = element("sidebar-all-chats")
        XCTAssertTrue(all.exists, "no way to all the chats:\n\(app.debugDescription)")
        let heading = element("sidebar-recent-fold")
        if heading.exists {
            XCTAssertLessThan(abs(all.frame.midY - heading.frame.midY), heading.frame.height,
                              "All is not on the chats' heading: All \(all.frame), heading \(heading.frame)")
            XCTAssertGreaterThan(all.frame.minX, heading.frame.minX, "All is not at the heading's trailing end")
        }
        all.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
        usleep(1_500_000)
        XCTAssertTrue(element("auto-conversations").waitForExistence(timeout: 10)
                        || app.navigationBars.firstMatch.exists,
                      "All opened nothing:\n\(app.debugDescription)")
        shot("all-chats")
    }

    /// A place in the drawer goes where the bar's does: More opens the cards.
    @MainActor func testADrawerPlaceGoesWhereTheBarGoes() {
        launch(["-tab", "assistant"])
        openDrawer()
        element("sidebar-place-more").coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
        usleep(1_500_000)
        XCTAssertTrue(element("more-page").waitForExistence(timeout: 10), "More did not open:\n\(app.debugDescription)")
        XCTAssertTrue(element("shell-tab-bar").exists, "the bar is gone after the drawer opened More")
        shot("more-from-drawer")
    }
}
