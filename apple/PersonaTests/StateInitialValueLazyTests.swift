import Foundation
import Testing
@testable import Persona

/// Targeted tests for the refactored `@State` lazy-initialization models (P3, docs/apple/performance.md):
/// constructing each model stays cheap and side-effect free, while lazy/deferred setup behaves identically on first use.
@MainActor
struct StateInitialValueLazyTests {
    #if os(iOS)
    @Test func placeSuggestionsDefersCompleterCreationUntilNonEmptyQuery() {
        let suggestions = PlaceSuggestions()
        #expect(!suggestions.hasCreatedCompleter, "creating PlaceSuggestions must not eagerly allocate MKLocalSearchCompleter")

        suggestions.update("   ", near: nil)
        #expect(!suggestions.hasCreatedCompleter, "whitespace/empty queries should not allocate the completer")
        #expect(suggestions.found.isEmpty && !suggestions.failed)

        suggestions.update("Coffee", near: nil)
        #expect(suggestions.hasCreatedCompleter, "first non-empty query lazily creates MKLocalSearchCompleter")

        suggestions.update("", near: nil)
        #expect(suggestions.found.isEmpty)
    }
    #endif

    @Test func dictationReadsDebugSampleLazilyAndHonorsExplicitOverrides() {
        #if DEBUG
        let defaults = UserDefaults.standard
        let previous = defaults.object(forKey: "showDictationSample")
        defer {
            if let previous {
                defaults.set(previous, forKey: "showDictationSample")
            } else {
                defaults.removeObject(forKey: "showDictationSample")
            }
        }

        defaults.removeObject(forKey: "showDictationSample")
        let dictation = Dictation()
        // Setting the default after init proves `Dictation.init()` did not eagerly snapshot UserDefaults.
        defaults.set("hello world", forKey: "showDictationSample")
        #expect(dictation.sample == "hello world")

        // Explicit assignment overrides the UserDefaults fallback, including setting nil.
        dictation.sample = "custom words"
        #expect(dictation.sample == "custom words")
        dictation.sample = nil
        #expect(dictation.sample == nil)
        #else
        let dictation = Dictation()
        #expect(!dictation.isListening)
        #endif
    }

    @Test func terminalUploadsDefersDebugSampleUntilMounted() {
        #if DEBUG
        let defaults = UserDefaults.standard
        let previous = defaults.object(forKey: "showTerminalUpload")
        defer {
            if let previous {
                defaults.set(previous, forKey: "showTerminalUpload")
            } else {
                defaults.removeObject(forKey: "showTerminalUpload")
            }
        }

        defaults.set(true, forKey: "showTerminalUpload")
        let uploads = TerminalUploads()
        #expect(uploads.names.isEmpty, "init must not read UserDefaults eagerly")
        #expect(uploads.status == nil)

        uploads.applyDebugSampleIfNeeded()
        #expect(uploads.names.count == 2)
        #expect(uploads.status != nil)

        // Calling a second time is idempotent and does not duplicate sample entries.
        uploads.applyDebugSampleIfNeeded()
        #expect(uploads.names.count == 2)
        #else
        let uploads = TerminalUploads()
        #expect(uploads.names.isEmpty)
        #endif
    }

    @Test func connectDeviceModelDefersClockReadUntilTickOrMake() {
        var nowCalls = 0
        let fixed = Date(timeIntervalSince1970: 1_800_000_000)
        let model = ConnectDeviceModel(deps: .init(api: { nil }, now: {
            nowCalls += 1
            return fixed
        }))
        #expect(nowCalls == 0, "init must not evaluate deps.now() during @State construction")
        #expect(model.now == .distantPast)

        model.tick()
        #expect(nowCalls == 1)
        #expect(model.now == fixed)
    }

    @Test func modelConfigurationModelDefersDepsResolutionAndStartsWithEmptyDraft() {
        var apiCalls = 0
        let model = ModelConfigurationModel(deps: .init(api: {
            apiCalls += 1
            return nil
        }))
        #expect(apiCalls == 0, "init must not touch deps.api() during @State construction")
        #expect(model.draft == .empty)
        #expect(model.draft.isEmpty)
    }

    #if os(iOS)
    @Test func composerHoldStartsWithTrivialState() {
        let hold = ComposerHold()
        #expect(!hold.holding && !hold.transcribing)
        #expect(hold.since == .distantPast)
        #expect(hold.heard.isEmpty)
    }
    #endif
}
