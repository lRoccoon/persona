import XCTest

/// Needs You's task rows fold to a line like its other rows (#25010; the web's since #24685): the line keeps why a task
/// stopped, and the row opens in place onto its Retry and Remove (a start that failed) or Continue (a turn the model
/// service cut off), and Open Task. The main conversation leaves those two tasks to their supervisor (#13167), so the
/// checks are in another conversation's tray; Mark Done on finished work held for the owner's OK is in the main one's.
/// Against scripts/mock/mock_hub.py with MOCK_TASKS=1 MOCK_TASKS_CUT=1
/// MOCK_MANAGERS=1 MOCK_TASKS_NO_ASKS=1 MOCK_MAIN_OTHER=1 (PERSONA_NEEDS_YOU_HUB). Each look in PERSONA_LOOKS (`light,dark`
/// by default) is checked, and PERSONA_SHOTS=<dir> keeps `needs-you-rows-<look>.png` (folded),
/// `needs-you-rows-failed-<look>.png`, `needs-you-rows-cut-<look>.png`, `needs-you-rows-open-task-<look>.png` and the
/// light `needs-you-rows-mark-done…` ones.
final class NeedsYouTaskRowsUITests: XCTestCase {
    private var app: XCUIApplication!
    private var hub = ""

    /// The to-do conversation, another conversation than the main one with MOCK_MAIN_OTHER=1.
    private static let conversation = "server/b2e4d6f8-0000-4000-8000-000000000001"
    /// The main conversation with MOCK_MAIN_OTHER=1 (the morning briefing).
    private static let main = "server/b2e4d6f8-0000-4000-8000-000000000002"
    private static let failed = ("设置页按钮对齐", "和这台电脑的连接断了")
    private static let cut = ("整理发布说明", "连不上模型服务")

    override func setUpWithError() throws {
        guard let h = ProcessInfo.processInfo.environment["PERSONA_NEEDS_YOU_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_TASKS=1 MOCK_TASKS_CUT=1 MOCK_MANAGERS=1 MOCK_TASKS_NO_ASKS=1 MOCK_MAIN_OTHER=1 (PERSONA_NEEDS_YOU_HUB)")
        }
        hub = h
        continueAfterFailure = true
    }

    override func tearDown() {
        app?.terminate()
        XCUIDevice.shared.appearance = .light
        super.tearDown()
    }

    @MainActor func testTaskRowsFoldAndOpenOntoTheirActions() {
        let looks = ProcessInfo.processInfo.environment["PERSONA_LOOKS"] ?? "light,dark"
        for look in looks.split(separator: ",").map(String.init) {
            launch(look)
            let failed = row(Self.failed.0), cut = row(Self.cut.0)
            XCTAssertTrue(failed.waitForExistence(timeout: 60), "\(look): the failed start in Needs You:\n\(app.debugDescription)")
            XCTAssertTrue(cut.waitForExistence(timeout: 10), "\(look): the cut-off task in Needs You:\n\(app.debugDescription)")
            sleep(2) // the sessions' states come in after the tasks
            // Folded: the line says why it stopped; the buttons wait in the opened row.
            XCTAssertEqual(failed.identifier, "action-tray.row", "\(look): the failed start folds to a line")
            XCTAssertTrue(failed.label.contains(Self.failed.1), "\(look): why it did not start, on its line: \(failed.label)")
            XCTAssertFalse(failed.label.contains("rpc: connection closed"), "\(look): the raw error on the line: \(failed.label)")
            XCTAssertEqual(cut.identifier, "action-tray.row", "\(look): the cut-off task folds to a line")
            XCTAssertTrue(cut.label.contains(Self.cut.1), "\(look): why it stopped, on its line: \(cut.label)")
            for id in ["action-tray.retry", "action-tray.remove", "action-tray.continue", "action-tray.open-task"] {
                XCTAssertFalse(app.buttons[id].exists, "\(look): \(id) before a row is opened")
            }
            shot("needs-you-rows-\(look)")

            // The failed start opened: its line stays, Retry, Remove and Open Task under it.
            failed.tap()
            XCTAssertTrue(app.buttons["action-tray.retry"].waitForExistence(timeout: 5), "\(look): Retry in the opened row:\n\(app.debugDescription)")
            XCTAssertTrue(app.buttons["action-tray.remove"].exists, "\(look): Remove in the opened row")
            XCTAssertTrue(app.buttons["action-tray.open-task"].exists, "\(look): Open Task in the opened row")
            XCTAssertFalse(app.buttons["action-tray.continue"].exists, "\(look): Continue before the cut-off task is opened")
            let opened = row(Self.failed.0)
            XCTAssertEqual(opened.identifier, "action-tray.row.open", "\(look): the failed start's row is open")
            XCTAssertTrue(opened.label.contains(Self.failed.1), "\(look): why it did not start stays on the opened line: \(opened.label)")
            sleep(1)
            shot("needs-you-rows-failed-\(look)")

            // The cut-off task opened too (another row opening does not close one): Continue under it.
            reveal(cut)
            cut.tap()
            XCTAssertTrue(app.buttons["action-tray.continue"].waitForExistence(timeout: 5), "\(look): Continue in the opened row:\n\(app.debugDescription)")
            XCTAssertEqual(app.buttons.matching(identifier: "action-tray.open-task").count, 2, "\(look): each opened row's Open Task")
            reveal(app.buttons["action-tray.continue"])
            sleep(1)
            shot("needs-you-rows-cut-\(look)")

            // Open Task: the tray steps aside for the task's details.
            let open = app.buttons.matching(identifier: "action-tray.open-task").element(boundBy: 1)
            reveal(open)
            open.tap()
            XCTAssertTrue(app.otherElements["action-tray.needs-you"].waitForNonExistence(timeout: 5), "\(look): the tray closes for the task")
            XCTAssertTrue(app.buttons["关闭"].waitForExistence(timeout: 10), "\(look): the task's details:\n\(app.debugDescription)")
            sleep(1)
            shot("needs-you-rows-open-task-\(look)")
        }
    }

    /// Finished work held for the owner's OK (the login task's pull request, 「等你批准合并」): its opened row has Mark Done,
    /// which takes two taps (the second says it closes without shipping), closes the task with Undo on the toast, and
    /// Undo brings it back to Needs You. In the main conversation, which lists every to-do.
    @MainActor func testHeldDeliveryMarksDoneWithUndo() {
        let title = "登录页加验证码"
        launch("light", conversation: Self.main)
        let held = row(title)
        XCTAssertTrue(held.waitForExistence(timeout: 60), "the held pull request in Needs You:\n\(app.debugDescription)")
        XCTAssertTrue(held.label.contains("等你批准合并"), "what holds it, on its line: \(held.label)")
        reveal(held)
        held.tap()
        let mark = app.buttons["action-tray.mark-done"]
        XCTAssertTrue(mark.waitForExistence(timeout: 5), "Mark Done in the opened row:\n\(app.debugDescription)")
        XCTAssertTrue(app.buttons["action-tray.open-task"].exists, "Open Task beside it")
        reveal(mark)
        sleep(1)
        shot("needs-you-rows-mark-done-light")
        mark.tap()
        let confirm = app.buttons["action-tray.mark-done.confirm"]
        XCTAssertTrue(confirm.waitForExistence(timeout: 5), "the first tap arms it")
        XCTAssertEqual(confirm.label, "暂不上线，确认完成？", "a pull request holds it: it closes without shipping")
        sleep(1)
        shot("needs-you-rows-mark-done-armed-light")
        confirm.tap()
        let undo = app.buttons["toast-action"]
        XCTAssertTrue(undo.waitForExistence(timeout: 10), "Undo on the toast:\n\(app.debugDescription)")
        XCTAssertTrue(app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", "已将「\(title)」标为完成")).firstMatch.exists,
                      "the toast says what closed:\n\(app.debugDescription)")
        XCTAssertTrue(row(title).waitForNonExistence(timeout: 10), "the closed task leaves Needs You")
        shot("needs-you-rows-mark-done-closed-light")
        undo.tap()
        XCTAssertTrue(row(title).waitForExistence(timeout: 15), "Undo brings the task back:\n\(app.debugDescription)")
    }

    // MARK: -

    @MainActor private func launch(_ look: String, conversation: String = NeedsYouTaskRowsUITests.conversation) {
        app?.terminate()
        XCUIDevice.shared.appearance = look == "dark" ? .dark : .light
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        // `-ui.scheme system`: the app follows the simulator's look and keeps its icon, so no icon notice comes over it.
        app.launchArguments = ["-pairURL", pair, "-tab", "assistant", "-app.tab", "assistant", "-openAssistant", conversation,
                               "-showActionTray", "needs-you", "-ui.scheme", "system",
                               "-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
        app.launchPinned()
    }

    /// The tray's row of the task titled `title`, folded or open.
    @MainActor private func row(_ title: String) -> XCUIElement {
        app.trayRows.matching(NSPredicate(format: "label CONTAINS %@", title)).firstMatch
    }

    /// Up the tray's list until the element is on screen (rows past the tray's cap scroll inside it).
    @MainActor private func reveal(_ element: XCUIElement) {
        let list = app.descendants(matching: .any)["action-tray.needs-you"].firstMatch
        for _ in 0..<6 where !(element.exists && element.isHittable) && list.exists {
            let from = list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.8))
            from.press(forDuration: 0.05, thenDragTo: from.withOffset(CGVector(dx: 0, dy: -list.frame.height * 0.5)),
                       withVelocity: .slow, thenHoldForDuration: 0.3)
        }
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
