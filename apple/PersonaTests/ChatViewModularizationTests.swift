import Foundation
import Testing

/// Guards the Track 4A modular split of `ChatView.swift` (#48979):
/// - Standalone subviews and coordinator extensions stay separated into focused files.
/// - Retired `ChatChrome.folds` stays absent across the split modules.
/// - Direct `AppStyle.current` reads and double `AnyView` erasures do not creep back in.
struct ChatViewModularizationTests {
    private static let chatDir = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .appending(path: "Persona/Views/Chat")

    private static let splitFiles = [
        "ChatView.swift",
        "ChatModalPresenter.swift",
        "ChatLifecycleDriver.swift",
        "ChatChromeModifiers.swift",
        "ChatComposerHost.swift",
        "WorkStepViews.swift",
        "SlashMenuViews.swift",
        "ChatStatusNotes.swift",
        "ChatLine.swift",
    ]

    private static func read(_ file: String) throws -> String {
        try String(contentsOf: chatDir.appending(path: file), encoding: .utf8)
    }

    @Test func chatViewDelegatesToExtractedCoordinators() throws {
        let chat = try Self.read("ChatView.swift")
        #expect(chat.contains("let stage1 = applyChatSurface(stage0)"))
        #expect(chat.contains("let stage2 = applyChatPresentation(stage1)"))
        #expect(chat.contains("let stage4 = applyChatSessionModals(stage3)"))
        #expect(chat.contains("let stage7 = applyChatSheetModals(stage6)"))
        #expect(chat.contains("let stage8 = applyChatModeConfirmAlert(stage7)"))
        #expect(chat.contains("return applyChatPageShell(stage9)"))
        #expect(chat.contains("applyChatMessageSheets("))

        let modals = try Self.read("ChatModalPresenter.swift")
        #expect(modals.contains("func applyChatSessionModals("))
        #expect(modals.contains("func applyChatDetailModals("))
        #expect(modals.contains("func applyChatSheetModals("))
        #expect(modals.contains("func applyChatMessageSheets("))
        #expect(modals.contains("func requestMode("))

        let lifecycle = try Self.read("ChatLifecycleDriver.swift")
        #expect(lifecycle.contains("func applyChatActivityTasks("))
        #expect(lifecycle.contains("func applyChatEnvironmentAndTasks("))
        #expect(lifecycle.contains("func applyChatLifecycleObservers("))
        #expect(lifecycle.contains("func applyChatPageShell("))
        #expect(lifecycle.contains("static func forwardDraft("))
        #expect(lifecycle.contains("final class ChatScratch"))
        #expect(lifecycle.contains("struct ChatSessionPlanDriver:"))
        #expect(lifecycle.contains("struct ChatWorkflowFoldsDriver:"))
        #expect(lifecycle.contains("struct ChatCodexFollowDriver:"))

        let chrome = try Self.read("ChatChromeModifiers.swift")
        #expect(chrome.contains("final class ChatChrome"))
        #expect(chrome.contains("func applyChatSurface("))
        #expect(chrome.contains("func applyChatSurfaceHeader("))
    }

    @Test func splitChatFilesKeepNoDeadFoldsAppStyleReadsOrDoubleAnyView() throws {
        for file in Self.splitFiles {
            let src = try Self.read(file)
            #expect(!src.contains("ChatChrome.folds"), "\(file) must not reference retired ChatChrome.folds")
            #expect(!src.contains("AppStyle.current"), "\(file) must read StyleSpec.current instead of AppStyle.current")
            #expect(!src.contains("return AnyView(top)"), "\(file) must not double-wrap AnyView(top)")
            #expect(!src.contains("AnyView(AgentActionMenuReader("), "\(file) must not double-wrap AgentActionMenuReader")
            #expect(!src.contains("AnyView(SessionReviewMenu("), "\(file) must not double-wrap SessionReviewMenu")
            #expect(!src.contains("return AnyView(capsule)"), "\(file) must not double-wrap compact floating capsule")
        }
    }
}
