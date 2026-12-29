import Testing
@testable import BeautifulUI

@Suite struct PromptTokenTests {
    @Test func findsTheTrailingMentionOrCommand() {
        #expect(PromptToken.parse("@") == PromptToken(kind: .mention, query: "", start: 0))
        #expect(PromptToken.parse("ask @Sco") == PromptToken(kind: .mention, query: "sco", start: 4))
        #expect(PromptToken.parse("/churn-p") == PromptToken(kind: .command, query: "churn-p", start: 0))
    }

    @Test func ignoresTriggersInsideWordsOrFinishedTokens() {
        #expect(PromptToken.parse("mail@home") == nil)
        #expect(PromptToken.parse("@Slack ") == nil)
        #expect(PromptToken.parse("a/b") == nil)
        #expect(PromptToken.parse("") == nil)
    }

    @MainActor @Test func modelSendsTextOrAttachments() {
        let model = PromptBarModel(selectedModelID: "m")
        #expect(!model.canSend)
        model.text = "  \n"
        #expect(!model.canSend)
        model.attachments = ["a.png"]
        #expect(model.canSend)
    }

    @MainActor @Test func dismissingHidesTheMenuToken() {
        let model = PromptBarModel(text: "@", selectedModelID: "m")
        #expect(model.token != nil)
        model.isMenuDismissed = true
        #expect(model.token == nil)
    }

    @Test func hostWordsFillTheirQuery() {
        var words = BUIStrings.standard
        words.noMatches = "没有「%@」"
        #expect(words.noMatches("tea") == "没有「tea」")
        #expect(BUIStrings.standard.noMatches("x") == "No matches for “x”")
    }

    @Test func picksTypeTheirInsertOrTheirName() {
        #expect(PromptCommand("/compact", detail: "").insert == nil)
        #expect(PromptCommand("/提交", detail: "", insert: "提交并推送").insert == "提交并推送")
        #expect(PromptToken.parse("看 @ios")?.kind == .mention)
        #expect(PromptToken.parse("/继")?.query == "继")
    }

    @Test func levelBarsPauseWhenOffscreenInactiveOrReducedMotion() {
        #expect(!PromptBarLevelBars.isPaused(eligible: true, reduceMotion: false, paused: false))
        #expect(PromptBarLevelBars.isPaused(eligible: false, reduceMotion: false, paused: false))
        #expect(PromptBarLevelBars.isPaused(eligible: true, reduceMotion: true, paused: false))
        #expect(PromptBarLevelBars.isPaused(eligible: true, reduceMotion: false, paused: true))

        var visibility = BUIVisibleWorkState()
        #expect(PromptBarLevelBars.isPaused(eligible: visibility.eligible(tabActive: true, sceneActive: true), reduceMotion: false))
        visibility.mounted = true
        #expect(!PromptBarLevelBars.isPaused(eligible: visibility.eligible(tabActive: true, sceneActive: true), reduceMotion: false))
        #expect(PromptBarLevelBars.isPaused(eligible: visibility.eligible(tabActive: false, sceneActive: true), reduceMotion: false))
        #expect(PromptBarLevelBars.isPaused(eligible: visibility.eligible(tabActive: true, sceneActive: false), reduceMotion: false))
        visibility.onScreen = false
        #expect(PromptBarLevelBars.isPaused(eligible: visibility.eligible(tabActive: true, sceneActive: true), reduceMotion: false))
    }

    @Test func levelBarsUseStaticRestHeightsWhenPausedAndBounceWhenActive() {
        let pausedScales = (0..<3).map { PromptBarLevelBars.barScale(index: $0, elapsed: 0.45, paused: true) }
        let pausedLater = (0..<3).map { PromptBarLevelBars.barScale(index: $0, elapsed: 5.2, paused: true) }
        #expect(pausedScales == pausedLater)
        #expect(pausedScales.allSatisfy { $0 >= 0.35 && $0 <= 1.0 })

        let atStart = PromptBarLevelBars.barScale(index: 0, elapsed: 0.0, paused: false)
        let atPeak = PromptBarLevelBars.barScale(index: 0, elapsed: 0.45, paused: false)
        #expect(abs(atStart - 0.35) < 0.001)
        #expect(abs(atPeak - 1.0) < 0.001)
    }
}
