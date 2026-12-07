import XCTest

/// The Demo Mode strip (#25136): it is drawn on every screen while demo mode is on, says the data is sample data and
/// offers one tap back to pairing. It had no test of its own, and landed with four design-guard breaks in it
/// (`TokenRatchetTests`, `TypeScaleTests`, `IconVocabularyTests`), which nothing outside those Swift tests reports.
/// TEST_RUNNER_PERSONA_SHOTS=<dir> keeps a frame of it.
final class DemoBannerTests: XCTestCase {
    private var app: XCUIApplication!

    override func setUpWithError() throws {
        continueAfterFailure = false
        app = XCUIApplication()
        app.launchArguments = ["-demo.on", "YES", "-openWelcome", "NO", "-dev.openChat", "", "-probes", "YES"]
    }

    @MainActor func testTheStripSaysItIsSampleDataAndOffersTheWayOut() {
        app.launchPinned()
        let banner = app.descendants(matching: .any)["demo.banner"].firstMatch
        XCTAssertTrue(banner.waitForExistence(timeout: 30), "no demo strip:\n\(app.debugDescription)")
        let exit = app.descendants(matching: .any)["demo.banner.exit"].firstMatch
        XCTAssertTrue(exit.exists, "the strip offers no way out:\n\(app.debugDescription)")
        // The strip is app chrome at the very top: it must not hang off the screen or cover its own button.
        XCTAssertGreaterThanOrEqual(banner.frame.minY, 0, "the strip starts above the screen: \(banner.frame)")
        XCTAssertTrue(banner.frame.contains(exit.frame), "Exit is outside the strip: \(exit.frame) in \(banner.frame)")
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
            try? app.screenshot().pngRepresentation
                .write(to: URL(fileURLWithPath: dir).appendingPathComponent("demo-banner.png"))
        }
    }

    /// #25371: the strip took room the shell never gave up, so it landed on the face and the Assistant | Agents
    /// switch — the first screen App Review sees in Demo Mode. Both layouts, because they draw different top bars.
    @MainActor func testTheStripPushesTheTopBarDownInTheSeparateLayout() {
        app.launchPinned()
        assertTheStripIsAboveTheTopBar()
    }

    @MainActor func testTheStripPushesTheTopBarDownInTheTabBarLayout() {
        app.launchArguments += ["-app.navigation", "tabs", "-shell.tabs.noticeSeen", "YES"]
        app.launchPinned()
        assertTheStripIsAboveTheTopBar()
    }

    @MainActor private func assertTheStripIsAboveTheTopBar() {
        let banner = app.descendants(matching: .any)["demo.banner"].firstMatch
        XCTAssertTrue(banner.waitForExistence(timeout: 30), "no demo strip:\n\(app.debugDescription)")
        // The face at the bar's leading edge, which opens the drawer; it is the highest thing in the top bar.
        let face = app.buttons["assistant-sidebar-button"].firstMatch
        XCTAssertTrue(face.waitForExistence(timeout: 30), "no top bar to check:\n\(app.debugDescription)")
        // A point of overlap is a covered tap target; the frames may touch.
        XCTAssertGreaterThanOrEqual(
            face.frame.minY, banner.frame.maxY - 1,
            "the strip \(banner.frame) covers the top bar's face \(face.frame)")
    }
}
