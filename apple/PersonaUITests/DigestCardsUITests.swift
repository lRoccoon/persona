import XCTest

/// The main chat's Today card and a routine's brief in their one digest look (the card audit's S16, #25225), against
/// scripts/mock/mock_hub.py with MOCK_TASKS=1 MOCK_MANAGERS=0 MOCK_TASKS_NO_ASKS=1 MOCK_TODAY_FAILED=1
/// MOCK_TASKS_PENDING_REVIEW=1 MOCK_TODAY_AT=1 (PERSONA_DIGEST_HUB). `testShots` only finds and shows the two cards, so it
/// also takes the "before" pictures on a build from before #25225; each look in PERSONA_LOOKS (`light,dark` by default) is
/// shot, and PERSONA_SHOTS=<dir> keeps `brief-<look>.png`, `brief-open-<look>.png`, `brief-end-<look>.png`,
/// `today-<look>.png` and (after #25225) `today-end-<look>.png`.
final class DigestCardsUITests: XCTestCase {
    private var app: XCUIApplication!
    private var hub = ""
    private static let main = "server/b2e4d6f8-0000-4000-8000-000000000001"

    override func setUpWithError() throws {
        guard let h = ProcessInfo.processInfo.environment["PERSONA_DIGEST_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_TASKS=1 MOCK_MANAGERS=0 MOCK_TASKS_NO_ASKS=1 MOCK_TODAY_FAILED=1 MOCK_TASKS_PENDING_REVIEW=1 MOCK_TODAY_AT=1 (PERSONA_DIGEST_HUB)")
        }
        hub = h
        continueAfterFailure = true
    }

    override func tearDown() {
        app?.terminate()
        XCUIDevice.shared.appearance = .light
        super.tearDown()
    }

    @MainActor func testShots() {
        let looks = ProcessInfo.processInfo.environment["PERSONA_LOOKS"] ?? "light,dark"
        for look in looks.split(separator: ",").map(String.init) {
            launch(look)
            // The brief is the chat's newest line: its top under the top bar, then its last hours opened.
            let brief = app.descendants(matching: .any)["brief.card"].firstMatch
            XCTAssertTrue(brief.waitForExistence(timeout: 60), "\(look): no brief card:\n\(app.debugDescription)")
            sleep(2)
            bringTop(brief)
            shot("brief-\(look)")
            let past = app.buttons["brief.past"]
            if past.exists, past.isHittable {
                past.tap()
                sleep(1)
                bringTop(brief)
                shot("brief-open-\(look)")
            }
            bringBottom(brief)
            shot("brief-end-\(look)")
            // The Today card is the day's first line, far up the chat.
            let today = todayCard
            for _ in 0..<30 where !(today.exists && today.isHittable) { app.swipeDown(velocity: .fast) }
            XCTAssertTrue(today.exists, "\(look): no Today card:\n\(app.debugDescription)")
            bringTop(today)
            shot("today-\(look)")
            // Its last sections (after #25225 the card is taller than a screen).
            let whole = app.descendants(matching: .any)["today.card"].firstMatch
            if whole.exists {
                bringBottom(whole)
                shot("today-end-\(look)")
            }
        }
    }

    /// The Today card's sections and rows (after #25225): what needs you with what each asks and its time, what did not go
    /// through first in Since Last Night, the meetings' Prepare and the chats' Go Through as the only buttons, and
    /// "N tasks in progress" opening the In Progress tray.
    @MainActor func testTodayRows() {
        launch("light")
        let today = todayCard
        XCTAssertTrue(app.descendants(matching: .any)["brief.card"].firstMatch.waitForExistence(timeout: 60), "the chat did not load")
        for _ in 0..<30 where !(today.exists && today.isHittable) { app.swipeDown(velocity: .fast) }
        bringTop(today)
        let card = app.descendants(matching: .any)["today.card"].firstMatch
        XCTAssertTrue(card.exists, "no Today card:\n\(app.debugDescription)")
        XCTAssertTrue(card.descendants(matching: .any)["digest.head.time"].exists, "the head says when the card was written")
        for section in ["needs", "past", "today", "messages"] {
            XCTAssertTrue(card.descendants(matching: .any)["digest.section.today.\(section)"].exists, "no \(section) section")
        }
        let waiting = card.buttons["today.row.waiting.todo_task_tests"]
        XCTAssertTrue(waiting.exists && waiting.label.contains("补齐网络层的单元测试"), waiting.debugDescription)
        XCTAssertTrue(waiting.label.contains("分钟前"), "the waiting row's time: \(waiting.label)")
        let review = card.buttons["today.row.review.todo_task_release"]
        XCTAssertTrue(review.exists && review.label.contains("等你验收"), review.debugDescription)
        let failed = card.buttons["today.row.failed.todo_task_align"]
        XCTAssertTrue(failed.exists && failed.label.contains("未能启动 — rpc: connection closed"), failed.debugDescription)
        XCTAssertTrue(card.buttons["today.row.meeting.meeting.0.action"].exists, "a meeting's Prepare")
        XCTAssertTrue(card.buttons["today.row.atMe.at-me.action"].exists, "the chats' Go Through")
        for word in ["查看", "全部"] {
            XCTAssertFalse(card.buttons[word].exists, "a resident \(word) button")
        }

        let working = card.buttons["today.row.working.working"]
        XCTAssertTrue(working.exists, "no working row")
        working.tap()
        XCTAssertTrue(app.otherElements["action-tray.running"].waitForExistence(timeout: 5), "the In Progress tray did not open:\n\(app.debugDescription)")
    }

    // MARK: -

    /// The Today card's head (before #25225 its label alone, after it the head with its time).
    private var todayCard: XCUIElement {
        app.descendants(matching: .any).matching(NSPredicate(format: "label BEGINSWITH %@", "今天要知道的")).firstMatch
    }

    @MainActor private func launch(_ look: String) {
        app?.terminate()
        XCUIDevice.shared.appearance = look == "dark" ? .dark : .light
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        // `-ui.scheme system`: the app follows the simulator's look and keeps its icon, so no icon notice comes over it.
        app.launchArguments = ["-pairURL", pair, "-app.tab", "assistant", "-tab", "assistant", "-openAssistant", Self.main,
                               "-ui.scheme", "system", "-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
        app.launchPinned()
        // The notification question from SpringBoard covers the chat on a fresh install.
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        let deny = springboard.buttons.matching(NSPredicate(format: "label IN %@", ["Don’t Allow", "Don't Allow", "不允许"])).firstMatch
        if deny.waitForExistence(timeout: 3) { deny.tap() }
    }

    /// Drags the chat until `element`'s top sits just under the top bar.
    @MainActor private func bringTop(_ element: XCUIElement) {
        let window = app.windows.firstMatch.frame
        let band = (window.minY + window.height * 0.12)...(window.minY + window.height * 0.3)
        let middle = app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5))
        for _ in 0..<12 where element.exists && !band.contains(element.frame.minY) {
            let down = element.frame.minY < band.lowerBound
            let distance = min(abs(element.frame.minY - (band.lowerBound + band.upperBound) / 2), window.height * 0.4)
            let to = middle.withOffset(CGVector(dx: 0, dy: down ? distance : -distance))
            middle.press(forDuration: 0.1, thenDragTo: to, withVelocity: .slow, thenHoldForDuration: 0.3)
        }
        sleep(1)
    }

    /// Drags the chat until `element`'s bottom sits above the action bar and the composer.
    @MainActor private func bringBottom(_ element: XCUIElement) {
        let window = app.windows.firstMatch.frame
        let band = (window.minY + window.height * 0.6)...(window.minY + window.height * 0.78)
        let middle = app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5))
        for _ in 0..<12 where element.exists && !band.contains(element.frame.maxY) {
            let down = element.frame.maxY < band.lowerBound
            let distance = min(abs(element.frame.maxY - (band.lowerBound + band.upperBound) / 2), window.height * 0.4)
            let to = middle.withOffset(CGVector(dx: 0, dy: down ? distance : -distance))
            middle.press(forDuration: 0.1, thenDragTo: to, withVelocity: .slow, thenHoldForDuration: 0.3)
        }
        sleep(1)
    }

    @MainActor private func shot(_ name: String) {
        let s = app.screenshot()
        let a = XCTAttachment(screenshot: s)
        a.name = name
        a.lifetime = .keepAlways
        add(a)
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
            try? s.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent(name + ".png"))
        }
    }
}
