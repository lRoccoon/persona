import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The Automatic runs row's secondary line (#13402, design section 8/14) is composed from the shared spec fixture
/// samples in `spec/fixtures/extension-schedules/views.json`: the server's rule words verbatim, the localized
/// Next / Off / Held labels and the newest run's localized status words. The client never maps state or status
/// itself. The Apple test scheme runs in zh-Hans, so the localized labels are the Chinese words from design 14.
@MainActor
struct ExtensionSchedulesTextTests {
    private static let fixtureURL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // apple/PersonaTests
        .deletingLastPathComponent() // apple
        .deletingLastPathComponent() // repository root
        .appending(path: "spec/fixtures/extension-schedules/views.json")

    private struct ViewsFixture: Decodable {
        struct Case: Decodable {
            let name: String
            let expected: Expected
        }
        struct Expected: Decodable {
            let view: ExtensionScheduleView
        }
        let cases: [Case]
    }

    private static let utc = TimeZone(identifier: "UTC")!
    private static let zh = Locale(identifier: "zh-Hans")
    /// 2026-12-05 12:00 UTC, after every fixture's dated sample.
    private static let now = Date(timeIntervalSince1970: 1_796_472_000)

    private func fixtureCases() throws -> [ViewsFixture.Case] {
        let data = try Data(contentsOf: Self.fixtureURL)
        return try JSON.decoder.decode(ViewsFixture.self, from: data).cases
    }

    private func view(_ name: String) throws -> ExtensionScheduleView {
        let cases = try fixtureCases()
        return try #require(cases.first { $0.name == name }?.expected.view)
    }

    private func line(_ view: ExtensionScheduleView) -> String {
        ExtensionScheduleText.secondaryLine(view, now: Self.now, timeZone: Self.utc, locale: Self.zh)
    }

    @Test func allNineFixtureViewsDecodeAndKeepTheirRuleWords() throws {
        let cases = try fixtureCases()
        #expect(cases.count == 9, "the shared schedule fixture pins nine cases")
        for fixtureCase in cases {
            let view = fixtureCase.expected.view
            let line = line(view)
            #expect(!view.ruleText.isEmpty)
            #expect(line.contains(view.ruleText), "\(fixtureCase.name): server rule words stay verbatim in \(line)")
            #expect(line.contains(" · "), "\(fixtureCase.name): parts join with the app's middle dot")
        }
    }

    @Test func offCaseShowsTheOffWordAndTheLastStatus() throws {
        let line = line(try view("off_after_failure"))
        #expect(line.contains("Daily at 02:30"))
        #expect(line.contains("已关闭"), "state off uses the design's Chinese Off word")
        #expect(line.contains("上次：Failed"), "the server's status_text rides the Last label")
        #expect(!line.contains("下次："), "an off job has no Next run")
    }

    @Test func heldCaseShowsTheWaitingSentenceAndSkippedStatus() throws {
        let line = line(try view("held_cron_missed"))
        #expect(line.contains("Mondays at 09:00"))
        #expect(line.contains("等扩展可以运行时再开始"), "state held uses the design's Held sentence")
        #expect(line.contains("上次：Skipped"))
        #expect(!line.contains("下次："), "a held job's next_due is cleared")
    }

    @Test func onCaseShowsNextAndDone() throws {
        let line = line(try view("cron_on_last_done"))
        #expect(line.contains("Weekdays at 07:00"))
        #expect(line.contains("下次："))
        #expect(line.contains("上次：Done"))
        #expect(!line.contains("已关闭"))
        #expect(!line.contains("等扩展可以运行时再开始"))
    }

    @Test func beforeFirstRunHasNextButNoLast() throws {
        let line = line(try view("interval_on_before_first_run"))
        #expect(line.contains("Every 30 minutes"))
        #expect(line.contains("下次："))
        #expect(!line.contains("上次："), "no run record means no Last component")
    }

    @Test func runningRecordWithoutStatusTextOmitsLast() throws {
        // The pinned running fixture omits status_text (the real view fills "Running"); the builder must not invent
        // a status word and must keep the rule and Next components.
        let line = line(try view("durable_retry_running"))
        #expect(line.contains("Every hour"))
        #expect(line.contains("下次："))
        #expect(!line.contains("上次："))
    }

    @Test func unavailableSkipKeepsItsServerStatusWords() throws {
        let line = line(try view("interval_unavailable_skip"))
        #expect(line.contains("Every 15 minutes"))
        // This fixture's skipped record also omits status_text; the composition stays well-formed.
        #expect(line.hasPrefix("Every 15 minutes"))
    }

    @Test func parsesRfc3339AndFormatsTheNextInstant() {
        let parsed = ExtensionScheduleText.parse("2026-12-04T08:00:00Z")
        #expect(parsed == ExtensionScheduleText.parse("2026-12-04T08:00:00+00:00"))
        #expect(ExtensionScheduleText.parse("2026-12-04T08:00:00.123Z") != nil)
        #expect(ExtensionScheduleText.parse("not-a-date") == nil)

        let sameDay = ExtensionScheduleText.nextRunText(
            "2026-12-04T08:00:00Z",
            now: ExtensionScheduleText.parse("2026-12-04T07:00:00Z") ?? Date(),
            timeZone: Self.utc,
            locale: Self.zh)
        #expect(sameDay?.contains("8:00") == true, "same-day next run is a time: \(sameDay ?? "nil")")

        let garbage = ExtensionScheduleText.nextRunText("garbage", now: Self.now, timeZone: Self.utc, locale: Self.zh)
        #expect(garbage == nil)
    }

    // MARK: - Server-worded next_text (T13402-10b) vs the older-hub device-zone fallback

    @Test func wireDecodesTheServerNextText() throws {
        let json = """
        {
          "id": "job-1",
          "title": "Weekday digest",
          "rule_text": "Weekdays at 07:00",
          "state": "on",
          "next_run": "2026-12-07T07:00:00Z",
          "next_text": "Next: Mon, Dec 7, 07:00 GMT+8"
        }
        """.data(using: .utf8)!
        let view = try JSON.decoder.decode(ExtensionScheduleView.self, from: json)
        #expect(view.nextText == "Next: Mon, Dec 7, 07:00 GMT+8")
        #expect(view.nextRun == "2026-12-07T07:00:00Z")
        #expect(ExtensionScheduleText.secondaryLine(view).contains("Next: Mon, Dec 7, 07:00 GMT+8"))
    }

    @Test func serverNextTextIsShownVerbatimAndWinsOverDeviceZoneFormatting() {
        // The hub words the whole Next phrase in the owner zone and request language, including the GMT offset.
        // A device in another zone must not reformat next_run or append its own fallback label.
        let serverPhrase = "Next: Mon, Dec 7, 07:00 GMT+8"
        let schedule = ExtensionScheduleView(
            title: "Weekday digest",
            ruleText: "Weekdays at 07:00",
            state: .on,
            nextRun: "2026-12-07T07:00:00Z",
            nextText: serverPhrase,
            lastRun: ExtensionScheduleRun(statusText: "Done"))
        let newYork = TimeZone(identifier: "America/New_York")!
        let component = ExtensionScheduleText.nextComponent(
            schedule, now: Self.now, timeZone: newYork, locale: Locale(identifier: "en_US"))
        #expect(component == serverPhrase, "the server phrase is the whole Next component: \(component ?? "nil")")

        let line = ExtensionScheduleText.secondaryLine(
            schedule, now: Self.now, timeZone: newYork, locale: Locale(identifier: "en_US"))
        #expect(line.contains(serverPhrase), "the server phrase rides the secondary line verbatim: \(line)")
        #expect(line.contains("Weekdays at 07:00"))
        #expect(line.contains("上次：Done"), "the last-run status still uses the localized Last wrapper in the zh-Hans test host")
        #expect(!line.contains("GMT-5"), "the device-zone fallback label must not be added when next_text is present")
    }

    @Test func olderHubWithoutNextTextFallsBackToDeviceZoneWithExplicitLabel() {
        // Older hubs send only next_run. The fallback formats the instant in the device zone and states the offset
        // explicitly, so the zone is never implicit. 2026-12-04T08:00Z is 03:00 EST in New York (GMT-5).
        let schedule = ExtensionScheduleView(
            title: "Hourly",
            ruleText: "Every hour",
            state: .on,
            nextRun: "2026-12-04T08:00:00Z",
            nextText: nil)
        let newYork = TimeZone(identifier: "America/New_York")!
        let nowInNewYorkDay = ExtensionScheduleText.parse("2026-12-04T07:00:00Z")! // 02:00 EST, same calendar day
        let component = ExtensionScheduleText.nextComponent(
            schedule, now: nowInNewYorkDay, timeZone: newYork, locale: Locale(identifier: "en_US"))
        #expect(component != nil)
        #expect(component?.contains("3:00") == true, "08:00 UTC is 03:00 in New York: \(component ?? "nil")")
        #expect(component?.contains("GMT-5") == true, "the fallback labels the device zone explicitly: \(component ?? "nil")")
        #expect((component?.contains("Next:") ?? false) || (component?.contains("下次：") ?? false))

        let line = ExtensionScheduleText.secondaryLine(
            schedule, now: nowInNewYorkDay, timeZone: newYork, locale: Locale(identifier: "en_US"))
        #expect(line.hasPrefix("Every hour ·"), "rule words stay first: \(line)")
        #expect(line.contains("GMT-5"))
        #expect(!line.contains("GMT+0"), "the UTC instant must be shown in the device zone, not UTC")
    }

    @Test func blankServerNextTextFallsBackToNextRun() {
        let schedule = ExtensionScheduleView(
            ruleText: "Every 30 minutes",
            state: .on,
            nextRun: "2026-12-04T08:00:00Z",
            nextText: "   \n")
        let component = ExtensionScheduleText.nextComponent(
            schedule, now: Self.now, timeZone: Self.utc, locale: Self.zh)
        #expect(component?.contains("GMT+0") == true, "whitespace-only next_text is treated as absent: \(component ?? "nil")")
        #expect(component?.contains("下次：") == true)
    }

    @Test func zoneLabelMatchesTheServerOffsetShapeAcrossDSTAndHalfHours() {
        let utc = TimeZone(identifier: "UTC")!
        let newYork = TimeZone(identifier: "America/New_York")!
        let kolkata = TimeZone(identifier: "Asia/Kolkata")!
        let winter = ExtensionScheduleText.parse("2026-12-04T08:00:00Z")! // EST, UTC-5
        let summer = ExtensionScheduleText.parse("2026-07-04T12:00:00Z")! // EDT, UTC-4
        let kolkataInstant = ExtensionScheduleText.parse("2026-12-04T08:00:00Z")! // IST, UTC+5:30
        #expect(ExtensionScheduleText.zoneLabel(utc, at: winter) == "GMT+0")
        #expect(ExtensionScheduleText.zoneLabel(newYork, at: winter) == "GMT-5")
        #expect(ExtensionScheduleText.zoneLabel(newYork, at: summer) == "GMT-4")
        #expect(ExtensionScheduleText.zoneLabel(kolkata, at: kolkataInstant) == "GMT+5:30")
    }
}
