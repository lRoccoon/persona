import Foundation
import Testing
@testable import Persona

/// The one time rule (`docs/design/DESIGN_SYSTEM.md` "5.8 Times"): `WhenText` replays spec/fixtures/time-rule, which the
/// web replays too, and says the card audit's eight moments in en, zh-Hans and ja.
@MainActor
struct WhenTextTests {
    private static let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        .deletingLastPathComponent()

    private struct Fixture: Decodable {
        struct Case: Decodable {
            struct Input: Decodable {
                var now: String
                var time_zone: String
                var at: String
            }
            struct Expected: Decodable {
                var form: String
                var count: Int?
                var date: String?
                var shows_year: Bool?
            }
            var name: String
            var input: Input
            var expected: Expected
        }
        var cases: [Case]
    }

    private static func fixture() throws -> Fixture {
        let data = try Data(contentsOf: repo.appending(path: "spec/fixtures/time-rule/cases.json"))
        return try JSONDecoder().decode(Fixture.self, from: data)
    }

    private static func calendar(_ zone: String) throws -> Calendar {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = try #require(TimeZone(identifier: zone))
        return cal
    }

    private static func date(_ iso: String) throws -> Date {
        try #require(ISO8601DateFormatter().date(from: iso), "\(iso)")
    }

    @Test func replaysTheSharedTable() throws {
        let fixture = try Self.fixture()
        #expect(fixture.cases.count >= 8)
        for c in fixture.cases {
            let cal = try Self.calendar(c.input.time_zone)
            let at = try Self.date(c.input.at)
            let form = WhenText.form(of: at, now: try Self.date(c.input.now), calendar: cal)
            switch c.expected.form {
            case "just_now": #expect(form == .justNow, "\(c.name)")
            case "minutes": #expect(form == .minutes(try #require(c.expected.count)), "\(c.name)")
            case "hours": #expect(form == .hours(try #require(c.expected.count)), "\(c.name)")
            case "date":
                #expect(form == .date(showsYear: try #require(c.expected.shows_year)), "\(c.name)")
                let day = cal.dateComponents([.year, .month, .day], from: at)
                let local = String(format: "%04d-%02d-%02d", day.year ?? 0, day.month ?? 0, day.day ?? 0)
                #expect(local == c.expected.date, "\(c.name)")
            default: Issue.record("\(c.name): unknown form \(c.expected.form)")
            }
        }
    }

    /// The card audit's table, "now" 2026-12-05 09:41 in Asia/Shanghai, in each language.
    @Test(arguments: [
        ("en", ["Just now", "18 min. ago", "3 hr. ago", "10 hr. ago", "Dec 4", "Dec 4", "Nov 28", "Dec 30, 2025"]),
        ("zh-Hans", ["刚刚", "18分钟前", "3小时前", "10小时前", "12月4日", "12月4日", "11月28日", "2025年12月30日"]),
        ("ja", ["たった今", "18 分前", "3 時間前", "10 時間前", "12月4日", "12月4日", "11月28日", "2025年12月30日"]),
    ])
    func saysTheAuditTable(_ language: String, _ texts: [String]) throws {
        let audit = try Self.fixture().cases.prefix(8)
        #expect(audit.count == texts.count)
        for (c, text) in zip(audit, texts) {
            let said = WhenText.text(try Self.date(c.input.at), now: try Self.date(c.input.now),
                                     calendar: try Self.calendar(c.input.time_zone), locale: Locale(identifier: language))
            #expect(said == text, "\(language) \(c.name)")
        }
    }

    /// The long-press and VoiceOver text carries the date and the minute, whichever form the row shows.
    /// A time ahead says how long is left; one already past, or none, says nothing (5.8, #23844).
    @Test func aTimeAheadSaysHowLongIsLeft() throws {
        let now = try Self.date("2026-12-06T10:00:00+08:00")
        let said = WhenText.ahead(now.addingTimeInterval(2 * 3600), now: now)
        #expect(!said.isEmpty && said.contains("2"), "\(said)")
        #expect(WhenText.ahead(now.addingTimeInterval(-3600), now: now) == "")
        #expect(WhenText.ahead(nil, now: now) == "")
        #expect(WhenText.ahead(Date(timeIntervalSince1970: 0), now: now) == "")
    }

    @Test func exactTimeHasTheDateAndMinute() throws {
        let cal = try Self.calendar("Asia/Shanghai")
        let at = try Self.date("2026-12-04T14:41:00+08:00")
        #expect(WhenText.exact(at, calendar: cal, locale: Locale(identifier: "zh-Hans")) == "2026年12月4日 14:41")
        let en = WhenText.exact(at, calendar: cal, locale: Locale(identifier: "en"))
        #expect(en.contains("Dec 4, 2026") && en.contains("2:41"), "\(en)")
    }
}
