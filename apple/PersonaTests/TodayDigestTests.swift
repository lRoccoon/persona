import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The Today card in the digest look it shares with a routine's brief (the card audit's S16, #25225; the web's
/// `TodayCard.tsx`): its sections, their rows and counts, what each row does, and the hub's times on them (#25119).
@MainActor
struct TodayDigestTests {
    private func decode<T: Decodable>(_ json: String, as: T.Type) throws -> T { try JSON.decoder.decode(T.self, from: Data(json.utf8)) }

    private let at = Date(timeIntervalSince1970: 1_793_700_000)

    /// Rows waiting for review and each task row's time decode; a card made before them has none, and still decodes.
    @Test func timesAndReviewDecode() throws {
        let item = try decode(#"""
        {"id":"f","conversation":"c1","at":"2026-11-03T00:00:00+08:00","kind":"today","ref":"2026-11-03",
         "body":{"date":"2026-11-03","done":[{"id":"t1","title":"博客迁移","at":"2026-11-03T06:00:00+08:00"}],
                 "waiting":[{"id":"t2","title":"补测试"}],
                 "pending_review":[{"id":"t3","title":"整理发布说明","at":"2026-11-03T07:30:00+08:00"},{"id":"t4","title":"换图标","at":"not a time"}]}}
        """#, as: FeedItem.self)
        let body = try #require(item.today)
        #expect(body.done?.first?.at == JSON.parseDate("2026-11-03T06:00:00+08:00"))
        #expect(body.waiting?.first?.at == nil) // a card made before #25119
        #expect(body.pendingReview?.map(\.id) == ["t3", "t4"])
        #expect(body.pendingReview?.first?.at == JSON.parseDate("2026-11-03T07:30:00+08:00"))
        #expect(body.pendingReview?.last?.at == nil) // a time it can't read is none, not a card that fails
    }

    /// A brief's own time (its head says it).
    @Test func briefTimeDecodes() throws {
        let brief = try decode(#"{"title":"早报","at":"2026-11-03T08:00:00+08:00","hours":12}"#, as: BriefBody.self)
        #expect(brief.at == JSON.parseDate("2026-11-03T08:00:00+08:00"))
        #expect(try decode(#"{"title":"早报","hours":12}"#, as: BriefBody.self).at == nil)
    }

    /// Needs You, Since Last Night, Today and Messages, in that order; each row does what the web's does.
    @Test func sectionsAndRows() throws {
        let today = TodayBody(date: "2026-11-03",
                              done: [.init(id: "d1", title: "博客迁移", at: at)],
                              waiting: [.init(id: "w1", title: "补测试", at: at), .init(id: "w2", title: "换图标")],
                              pendingReview: [.init(id: "r1", title: "整理发布说明", at: at)],
                              working: 2,
                              meetings: [.init(start: at.addingTimeInterval(3600), end: at.addingTimeInterval(7200), title: "设计评审")],
                              atMe: [.init(name: "发布群", unread: 3, preview: "能赶上吗"), .init(name: "客户群", unread: 1, preview: nil)],
                              unread: 4,
                              failed: [.init(kind: "task", id: "f1", title: "对齐按钮", at: at, why: "rpc: connection closed")],
                              failedTotal: 1)
        let digest = TodayDigest(today, asks: ["w1": "用哪个测试框架？", "w2": ""])
        #expect(digest.sections.map(\.name) == [.needs, .past, .today, .messages])

        let needs = digest.sections[0]
        #expect(needs.title == "需要你" && needs.count == 3 && needs.more == 0)
        #expect(needs.rows.map(\.kind) == [.waiting, .waiting, .review])
        #expect(needs.rows[0].detail == "用哪个测试框架？" && needs.rows[0].at == at && needs.rows[0].run == .open("w1"))
        #expect(needs.rows[1].detail == nil && needs.rows[1].at == nil) // asks nothing the app knows; no time yet
        #expect(needs.rows[2].detail == "等你验收" && needs.rows[2].run == .open("r1"))

        let past = digest.sections[1]
        #expect(past.title == "昨晚以来" && past.count == 2)
        #expect(past.rows.map(\.kind) == [.failed, .done]) // what did not go through first
        #expect(past.rows[0].detail == "未能启动 — rpc: connection closed" && past.rows[0].at == at && past.rows[0].run == .open("f1"))
        #expect(past.rows[1].at == at && past.rows[1].run == .open("d1"))

        let day = digest.sections[2]
        #expect(day.title == "今天" && day.count == nil)
        #expect(day.rows.map(\.kind) == [.working, .meeting])
        #expect(day.rows[0].title == "2 个任务进行中" && day.rows[0].run == .runningTray) // the In Progress tray, not the board
        // a meeting later today keeps its clock time (the one time rule is for the past) and Prepare says it to Persona
        #expect(day.rows[1].title == "设计评审")
        #expect(day.rows[1].detail == at.addingTimeInterval(3600).formatted(.dateTime.hour(.defaultDigits(amPM: .omitted)).minute()))
        if case .say? = day.rows[1].run {} else { Issue.record("Prepare does not say anything to Persona") }

        let messages = digest.sections[3]
        #expect(messages.title == "消息" && messages.rows.count == 1 && messages.rows[0].kind == .atMe)
        #expect(messages.rows[0].detail == "发布群：能赶上吗\n客户群")
    }

    /// A section shows three rows and says how many more; Since Last Night counts every failure the hub had, past its list.
    @Test func sectionsShowThreeRows() throws {
        let refs = (1...5).map { TodayBody.TaskRef(id: "w\($0)", title: "任务 \($0)") }
        let failed = [TodayBody.Failed(kind: "routine", id: "rt", title: "周报", at: at, why: " "),
                      TodayBody.Failed(kind: "routine", id: "ev", title: "晚间回顾", at: at, skipped: true)]
        let today = TodayBody(date: "2026-11-03", done: [.init(id: "d1", title: "博客迁移"), .init(id: "d2", title: "换图标")],
                              waiting: refs, failed: failed, failedTotal: 6)
        let digest = TodayDigest(today, routines: false)
        let needs = digest.sections[0]
        #expect(needs.count == 5 && needs.rows.count == 3 && needs.more == 2)
        let past = digest.sections[1]
        #expect(past.count == 8 && past.rows.map(\.id) == ["rt", "ev", "d1"] && past.more == 5)
        #expect(past.rows[0].detail == "运行失败") // a blank why says nothing
        #expect(past.rows[1].detail == "已跳过")
        #expect(past.rows[0].run == nil) // no way to Scheduled Tasks from here (the Mac): the row opens nothing
        #expect(TodayDigest(today, routines: true).sections[1].rows[0].run == .routines)
    }

    /// The phone's reminders due today are Today's rows too (iPhone only); nothing at all is no section.
    @Test func remindersAndNothing() throws {
        let empty = TodayDigest(TodayBody(date: "2026-11-03"))
        #expect(empty.sections.isEmpty)
        let due = TodayReminder(title: "交水费", due: at)
        let digest = TodayDigest(TodayBody(date: "2026-11-03"), reminders: [due, TodayReminder(title: "买牛奶", due: nil)])
        #expect(digest.sections.map(\.name) == [.today])
        let rows = digest.sections[0].rows
        #expect(rows.map(\.kind) == [.reminder, .reminder] && rows[1].detail == "提醒" && rows.allSatisfy { $0.run == nil })
        #expect(rows[0].detail?.contains(at.formatted(.dateTime.hour(.defaultDigits(amPM: .omitted)).minute())) == true)
    }
}
