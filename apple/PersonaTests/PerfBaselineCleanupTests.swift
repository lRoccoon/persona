import Foundation
import PersonaWire
import Testing
import UIKit
@testable import Persona

@MainActor
struct PerfBaselineCleanupTests {
    @Test func localeCachesPopulateAndStayBoundedForFleetStateStateNamesAndIslandPreview() {
        StateName.clearCachesForTests()
        FleetText.clearCachesForTests()
        IslandPreviewText.clearCachesForTests()

        // StateName cached per-locale words and counts.
        #expect(StateName.count(.needsYou, 2) == "2 个需要你")
        #expect(StateName.count(.working, 3) == "3 个工作中")
        #expect(StateName.count(.unread, 1) == "1 个完成未看")
        #expect(StateName.markAllSeen() == "全部标为已看")
        #expect(StateName.markAllSeen(4) == "全部标为已看（4）")
        let countAfterFirstPass = StateName.cachedCountEntriesForTests
        #expect(countAfterFirstPass == 4)
        // Repeat lookups hit the cache without growing entry count.
        #expect(StateName.count(.needsYou, 2) == "2 个需要你")
        #expect(StateName.markAllSeen(4) == "全部标为已看（4）")
        #expect(StateName.cachedCountEntriesForTests == countAfterFirstPass)

        // FleetText template & static caches resolve interpolated strings identically across calls.
        let perm = FleetState.Item(id: "m/s", title: "t", kind: .permission, detail: "Bash: ls")
        let plan = FleetState.Item(id: "m/s", title: "t", kind: .plan, detail: "Refactor")
        #expect(FleetText.line(perm) == "授权：Bash: ls")
        #expect(FleetText.line(plan) == "计划：Refactor")
        #expect(FleetText.background == "后台")
        #expect(FleetText.more(5) == "+5 个")
        #expect(FleetText.stat(.tpm(1200)) == "1.2K/分")
        #expect(FleetText.stat(.tokens(3400)) == "今日 3.4K")
        #expect(FleetText.stat(.requests(15)) == "今日 15 次")
        #expect(FleetText.stat(.load(name: "", percent: 140)) == "负载 每核 1.4")
        #expect(FleetText.stat(.load(name: "MacBook", percent: 140)) == "MacBook 每核 1.4")
        #expect(IslandSlot.status.title == "状态数量")
        #expect(IslandPrefs.Preset.a.title == "状态")
        let templatesAfterFirstPass = FleetText.cachedTemplateCountForTests
        #expect(templatesAfterFirstPass >= 10)
        // Different dynamic payloads reuse the same per-locale template cache entries.
        #expect(FleetText.line(FleetState.Item(id: "m/s", title: "t", kind: .permission, detail: "Read: a.swift")) == "授权：Read: a.swift")
        #expect(FleetText.stat(.load(name: "Mini", percent: 80)) == "Mini 每核 0.8")
        #expect(FleetText.cachedTemplateCountForTests == templatesAfterFirstPass)

        // IslandPreviewText caches static labels and interpolated templates per locale.
        #expect(IslandPreviewText.timer == "计时")
        #expect(IslandPreviewText.empty == "空")
        #expect(IslandPreviewText.sidesLabel("1 个工作中", "计时") == "1 个工作中，计时")
        #expect(IslandPreviewText.sharedLabel("2 个需要你") == "和其他 App 共用时：2 个需要你")
        let islandEntries = IslandPreviewText.cachedEntriesForTests
        #expect(islandEntries == 4)
        #expect(IslandPreviewText.sidesLabel("3 个工作中", "空") == "3 个工作中，空")
        #expect(IslandPreviewText.cachedEntriesForTests == islandEntries)
    }

    @Test func larkCardNodesAssignStableHierarchicalAndDeduplicatedIDs() {
        let cardBody: JSONValue = .object([
            "tag": .string("body"),
            "children": .array([
                .object([
                    "tag": .string("div"),
                    "id": .string("intro"),
                    "children": .array([
                        .object(["tag": .string("plain_text"), "text": .string("Hello")]),
                        .object(["tag": .string("plain_text"), "text": .string("World")])
                    ])
                ]),
                .object([
                    "tag": .string("action"),
                    "children": .array([
                        .object(["tag": .string("button"), "actionId": .string("approve")]),
                        .object(["tag": .string("button"), "actionId": .string("approve")])
                    ])
                ])
            ])
        ])

        let root = LarkCardNode(cardBody, path: "body")
        let top = root.children
        #expect(top.count == 2)
        #expect(top[0].id == "body/div#intro")
        #expect(top[1].id == "body/1:action")

        // Nested children inherit parent path and stay distinct.
        let nested = top[0].children
        #expect(nested.map(\.id) == ["body/div#intro/0:plain_text", "body/div#intro/1:plain_text"])

        // Duplicate explicit IDs among siblings are deduplicated deterministically.
        let buttons = top[1].children
        #expect(buttons.map(\.id) == ["body/1:action/button#approve", "body/1:action/button#approve#1"])

        // Reordering an explicitly-identified sibling preserves its exact ID.
        let reorderedBody: JSONValue = .object([
            "tag": .string("body"),
            "children": .array([
                .object(["tag": .string("hr")]),
                cardBody["children"]?.array?.first ?? .null
            ])
        ])
        let reordered = LarkCardNode(reorderedBody, path: "body").children
        #expect(reordered[0].id == "body/0:hr")
        #expect(reordered[1].id == "body/div#intro")
    }

    @Test func larkCardNodeViewUsesViewBuilderWithoutAnyView() throws {
        let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let source = try String(contentsOf: apple.appending(path: "Persona/Views/Inbox/Lark/LarkCard.swift"), encoding: .utf8)
        #expect(!source.contains("AnyView("), "LarkCard.swift should render via @ViewBuilder without AnyView wrappers")
    }

    @Test func chatPinShowUsesLocalListFrameInOffsetSheet() {
        final class RecordingScrollView: UIScrollView {
            var requestedOffset: CGPoint?
            override func setContentOffset(_ contentOffset: CGPoint, animated: Bool) {
                requestedOffset = contentOffset
                super.setContentOffset(contentOffset, animated: false)
            }
        }

        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        let sheet = UIView(frame: CGRect(x: 0, y: 160, width: 390, height: 500))
        let list = RecordingScrollView(frame: CGRect(x: 0, y: 0, width: 390, height: 500))
        list.contentInsetAdjustmentBehavior = .never
        list.contentSize = CGSize(width: 390, height: 2000)
        list.contentInset = UIEdgeInsets(top: 60, left: 0, bottom: 50, right: 0)
        list.contentOffset = CGPoint(x: 0, y: 140)
        sheet.addSubview(list)
        window.addSubview(sheet)
        window.layoutIfNeeded()

        let pin = ChatPin()
        pin.attach(list, owner: ObjectIdentifier(list))
        // `MessageMenu.area` local frame starts at y=0 even though the sheet starts at window y=160.
        pin.listFrame = CGRect(x: 0, y: 0, width: 390, height: 500)
        pin.moved("sent-1", to: ChatPin.Spot(y: 150, content: 800))

        // Expanded bottom is 80 pt past `edge` (500 - 60 = 440), with 100 pt of `room` (150 - 50).
        // Mixing window frame (`minY = 160`) with local `y = 150` would compute `room = -60` and skip scrolling.
        pin.show("sent-1", bottom: 520)
        #expect(list.requestedOffset != nil)
        #expect(abs((list.requestedOffset?.y ?? .nan) - 60) < 0.5)
    }
}
