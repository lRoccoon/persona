import Foundation
import Testing
@testable import Persona

/// The routed-task chip's dismiss control must keep a full finger-sized hit target (#18013).
struct RouteChipTests {
    @Test @MainActor func closeButtonKeepsAtLeastA44PointTarget() {
        #expect(RouteChip.closeTapTarget >= 44)
    }
}

/// Main-chat clear stays in the "/" list and the title menu, not an attachment menu (#18013).
struct MainClearAttachmentMenuTests {
    private static let apple = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    @Test func mainClearIsAbsentFromBothIOSAttachmentMenus() throws {
        for source in [
            "Persona/Views/Chat/ChatView.swift",
            "Persona/Views/Chat/ChatComposerHost.swift",
            "Persona/Views/Assistant/AssistantView.swift",
        ] {
            let text = try String(contentsOf: Self.apple.appending(path: source), encoding: .utf8)
            #expect(!text.contains("attach-main-clear"), "\(source) must not put main clear in +")
        }
    }
}
