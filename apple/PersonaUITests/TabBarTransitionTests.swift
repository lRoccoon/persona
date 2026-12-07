import XCTest

/// What the Tab Bar layout looks like *while* it moves (#24480, beta 343's three reports). Every shot batch 1 and 2
/// took was of a resting screen, and all three faults live in the frames between: the old Assistant | Agents pill is
/// drawn only while the strip slides (`ShellMovingBar`), the slide goes the way the strip is ordered rather than the
/// way the bar is, and the page's height changes as a page is pushed. Against scripts/mock/mock_hub.py
/// (PERSONA_MOCK_HUB), on an iPhone simulator; TEST_RUNNER_PERSONA_SHOTS=<dir> keeps the frames.
final class TabBarTransitionTests: XCTestCase {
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
                               "-shell.tabs.noticeSeen", "YES", "-probes", "YES"] + extra
        app.launchPinned(navigation: false)
    }

    @MainActor private func element(_ id: String) -> XCUIElement { app.descendants(matching: .any)[id].firstMatch }

    /// The first row of the Agents list a finger can reach (`agents.row`, as AgentsReturnTests opens one). The list's
    /// rows are buttons, not cells, and some are folded under their machine's line until it is opened.
    @MainActor private func agentsRow() -> XCUIElement? {
        let rows = app.buttons.matching(identifier: "agents.row")
        guard rows.firstMatch.waitForExistence(timeout: 20) else { return nil }
        return (0..<min(rows.count, 8)).map { rows.element(boundBy: $0) }.first { $0.isHittable }
    }

    /// Frames as fast as XCUI will take them, for the moments between two resting screens.
    @MainActor private func burst(_ name: String, frames: Int = 10) {
        for i in 0..<frames { shot(name, i) }
    }

    /// One numbered frame of a burst.
    @MainActor private func shot(_ name: String, _ i: Int) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try? app.screenshot().pngRepresentation
            .write(to: URL(fileURLWithPath: dir).appendingPathComponent(String(format: "%@-%02d.png", name, i)))
    }

    /// Waits for the strip to come to rest and gives its position (the slot it rests in).
    @MainActor private func settle() { usleep(1_500_000) }

    @MainActor private func restingPosition() -> Double? {
        for _ in 0..<80 {
            if let s = app.shellShown, !s.moving, !s.lingering { return s.position }
            usleep(100_000)
        }
        return nil
    }

    /// The strip's order is the bar's order. The bar reads Agents · Assistant · (Messages), so the slot Agents rests
    /// in must lie to the left of Assistant's: the slot is what decides which way a switch slides and which way a
    /// drag goes, so this is the direction itself, not a picture of it. On a real phone the strip kept the old
    /// Assistant-then-Agents order, so tapping Agents — the leftmost place — brought it in from the right (beta 343).
    @MainActor func testTheStripIsOrderedAsTheBarIs() throws {
        launch(["-tab", "assistant"])
        XCTAssertTrue(element("shell-tab-bar").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        guard let assistant = restingPosition() else { return XCTFail("the strip never came to rest:\n\(app.shellTrace)") }

        element("shell-tab-agents").tap()
        guard let agents = restingPosition() else { return XCTFail("the strip never came to rest on Agents:\n\(app.shellTrace)") }
        XCTAssertEqual(app.shellShown?.selected, "agents", "the Agents place did not come up:\n\(app.shellTrace)")
        XCTAssertLessThan(agents, assistant,
                          "Agents is the leftmost place on the bar but sits to the right of Assistant on the strip, "
                          + "so switching to it slides the wrong way:\n\(app.shellTrace)")

        element("shell-tab-assistant").tap()
        guard let back = restingPosition() else { return XCTFail("the strip never came back:\n\(app.shellTrace)") }
        XCTAssertEqual(back, assistant, accuracy: 0.01, "Assistant does not rest where it did:\n\(app.shellTrace)")
    }

    /// A drag from the screen's left edge opens the drawer, wherever the strip rests: in this layout the places lie
    /// side by side in the bar's order, so the page under the finger has somewhere to go on both sides and the drawer
    /// can no longer own "a drag to the right" (the owner, 2026-12-07). The edge is the drawer's, the middle is the
    /// places'.
    @MainActor func testADragFromTheEdgeOpensTheDrawer() throws {
        launch(["-tab", "assistant"])
        XCTAssertTrue(element("shell-tab-bar").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        _ = restingPosition()
        let from = app.coordinate(withNormalizedOffset: CGVector(dx: 0.01, dy: 0.5))
        from.press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: CGVector(dx: 0.85, dy: 0.5)))
        settle()
        XCTAssertEqual(app.shellShown?.drawerOpen, true, "an edge drag did not open the drawer:\n\(app.shellTrace)")
        XCTAssertEqual(app.shellShown?.selected, "assistant", "an edge drag changed the place too:\n\(app.shellTrace)")
    }

    /// A drag across the middle of the page changes place, the way the bar reads: on Assistant a drag to the right
    /// goes to Agents, which lies to its left on the bar.
    @MainActor func testADragAcrossTheMiddleChangesPlace() throws {
        launch(["-tab", "assistant"])
        XCTAssertTrue(element("shell-tab-bar").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        _ = restingPosition()
        let from = app.coordinate(withNormalizedOffset: CGVector(dx: 0.30, dy: 0.45))
        from.press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: CGVector(dx: 0.97, dy: 0.45)))
        _ = restingPosition()
        XCTAssertEqual(app.shellShown?.drawerOpen, false, "a drag across the middle opened the drawer:\n\(app.shellTrace)")
        XCTAssertEqual(app.shellShown?.selected, "agents",
                       "a drag to the right did not go to Agents, which the bar puts on the left:\n\(app.shellTrace)")
    }

    /// Agents is the leftmost place: a drag to the right across its middle has nowhere to go, and does not open the
    /// drawer either (the owner's call, 2026-12-07) — the edge is the only way in, which makes the rule one sentence.
    @MainActor func testTheLeftmostPlaceDoesNothingOnARightwardDragInTheMiddle() throws {
        launch(["-tab", "dev", "-openAgentsFresh", "YES"])
        XCTAssertTrue(element("shell-tab-bar").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        _ = restingPosition()
        let from = app.coordinate(withNormalizedOffset: CGVector(dx: 0.30, dy: 0.45))
        from.press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: CGVector(dx: 0.97, dy: 0.45)))
        settle()
        XCTAssertEqual(app.shellShown?.drawerOpen, false,
                       "a drag across the middle of the leftmost place opened the drawer:\n\(app.shellTrace)")
        XCTAssertEqual(app.shellShown?.selected, "agents", "the leftmost place did not stay put:\n\(app.shellTrace)")
    }

    /// A page pushed over a place keeps the system's own back gesture: the drawer must not take the left edge there.
    @MainActor func testAPushedPageKeepsTheSystemBackEdge() throws {
        launch(["-tab", "dev", "-openAgentsFresh", "YES"])
        XCTAssertTrue(element("shell-tab-bar").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        _ = restingPosition()
        guard let row = agentsRow() else { return XCTFail("no chat to open on the Agents page:\n\(app.debugDescription)") }
        row.tap()
        settle()
        XCTAssertEqual(app.shellShown?.workRoot, false, "the chat was not pushed:\n\(app.shellTrace)")
        let from = app.coordinate(withNormalizedOffset: CGVector(dx: 0.01, dy: 0.5))
        from.press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: CGVector(dx: 0.85, dy: 0.5)))
        settle()
        XCTAssertEqual(app.shellShown?.drawerOpen, false,
                       "the drawer took the left edge from the system's back gesture on a pushed page:\n\(app.shellTrace)")
    }

    /// The frames of a switch, for the pill that is drawn only while the strip slides.
    @MainActor func testASwitchIsShotThroughout() throws {
        launch(["-tab", "assistant"])
        XCTAssertTrue(element("shell-tab-bar").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        _ = restingPosition()
        element("shell-tab-agents").tap()
        burst("switch-to-agents")
        _ = restingPosition()
        element("shell-tab-assistant").tap()
        burst("switch-to-assistant")
        _ = restingPosition()
    }

    /// The frames of a push: the page gives the bar its room at a place's root and takes it back for a pushed page,
    /// and on a real phone the foot went blank for a moment as it did (beta 343).
    @MainActor func testAPushIsShotThroughout() throws {
        launch(["-tab", "dev", "-openAgentsFresh", "YES"])
        XCTAssertTrue(element("shell-tab-bar").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        _ = restingPosition()
        guard let row = agentsRow() else { return XCTFail("no chat to open on the Agents page:\n\(app.debugDescription)") }
        let foot = app.frame.maxY
        row.tap()
        // The composer is watched through the push, not after it. The page gave the bar its room out of its own
        // height, and while that height changed the page's content laid out for the height it was heading to: the
        // composer hung below the screen's foot behind a bare band, which came right again a moment later and so left
        // nothing for a resting shot to find (beta 343).
        var lowest = foot
        for i in 0..<12 {
            let f = element("shell-composer-field").frame
            if f.height > 0 { lowest = max(lowest, f.maxY) }
            shot("push-a-chat", i)
        }
        XCTAssertTrue(element("shell-composer-field").waitForExistence(timeout: 10)
                      || app.textViews.firstMatch.waitForExistence(timeout: 5),
                      "the chat never came up:\n\(app.shellTrace)")
        XCTAssertLessThanOrEqual(lowest, foot + 1,
                                 "the composer hung \(Int(lowest - foot)) pt below the screen's foot while the chat "
                                 + "was pushed, which is the bare band at the foot:\n\(app.shellTrace)")
    }
}
