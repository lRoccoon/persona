import Foundation
import Testing
@testable import Persona

/// Verifies registered `PrefKey` storage names, defaults, parameterized factory keys, and backward compatibility
/// with existing `UserDefaults` data across the migrated hotspot modules (#48987).
@MainActor
struct PrefRegistryHotspotTests {
    private func makeSuite(_ prefix: String) -> (UserDefaults, String) {
        let name = "\(prefix).\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return (defaults, name)
    }

    @Test func inboxAndNewChatKeysPreserveLegacyStorageNamesAndDefaults() {
        let (defaults, suite) = makeSuite("PrefRegistryInboxNewChat")
        defer { defaults.removePersistentDomain(forName: suite) }

        // Legacy string writes are read identically through typed PrefKeys
        defaults.set("feishu", forKey: "inbox.source")
        defaults.set("dm", forKey: "inbox.kind")
        defaults.set("/work", forKey: "inbox.folder")
        defaults.set("time", forKey: "inbox.grouping")
        defaults.set("{\"|action|lark\":false}", forKey: "inbox.folds")
        defaults.set("macbook", forKey: "newChat.machine")

        #expect(defaults.pref(.inboxSource) == "feishu")
        #expect(defaults.pref(.inboxKind) == "dm")
        #expect(defaults.pref(.inboxFolder) == "/work")
        #expect(defaults.pref(.inboxGrouping) == "time")
        #expect(defaults.pref(.inboxFolds) == "{\"|action|lark\":false}")
        #expect(defaults.pref(.newChatMachine) == "macbook")

        // Parameterized per-machine NewChat keys isolate by machine ID and match exact legacy key format
        let cwdA = PrefKey.newChatCwd(machine: "m1")
        let cwdB = PrefKey.newChatCwd(machine: "m2")
        #expect(cwdA.name == "cwd.m1")
        #expect(PrefKey.newChatLauncher(machine: "m1").name == "launcher.m1")
        #expect(PrefKey.newChatMode(machine: "m1").name == "mode.m1")
        #expect(PrefKey.newChatEffort(machine: "m1").name == "effort.m1")

        #expect(defaults.setPref("/repo/a", for: cwdA))
        #expect(!defaults.setPref("/repo/a", for: cwdA), "unchanged write is suppressed")
        #expect(defaults.pref(.newChatCwdOptional(machine: "m1")) == "/repo/a")
        #expect(defaults.pref(.newChatCwdOptional(machine: "m2")) == nil)
        #expect(defaults.pref(cwdB) == "")
        #expect(defaults.removePref(PrefKey.newChatCwdOptional(machine: "m1")))
        #expect(defaults.pref(.newChatCwdOptional(machine: "m1")) == nil)
    }

    @Test func translationAndRecordingDayAudioKeysMatchLegacyDefaults() {
        let (defaults, suite) = makeSuite("PrefRegistryTranslationAudio")
        defer { defaults.removePersistentDomain(forName: suite) }

        #expect(!defaults.pref(.translationEnabled))
        #expect(defaults.pref(.translationTarget) == "zh-Hans")
        #expect(defaults.pref(.translationMail))
        #expect(defaults.pref(.translationChats) == "")
        #expect(defaults.pref(TranslationPrefs.replyModePref) == .bilingual)

        #expect(defaults.setPref(.translation, for: TranslationPrefs.replyModePref))
        #expect(defaults.string(forKey: "translate.replyMode") == ReplyTranslationMode.translation.rawValue)

        // RecordingDayAudioDefaults
        #expect(!RecordingDayAudioDefaults.uploadEnabled(defaults))
        #expect(RecordingDayAudioDefaults.wifiOnly(defaults))
        #expect(!RecordingDayAudioDefaults.stagingSupported(defaults))

        RecordingDayAudioDefaults.setUploadEnabled(true, defaults)
        RecordingDayAudioDefaults.setWiFiOnly(false, defaults)
        RecordingDayAudioDefaults.setStagingSupported(true, defaults)
        #expect(RecordingDayAudioDefaults.uploadEnabled(defaults))
        #expect(!RecordingDayAudioDefaults.wifiOnly(defaults))
        #expect(RecordingDayAudioDefaults.stagingSupported(defaults))
    }

    @Test func splitNavigationMeetingAttendanceAndWatchCommandKeysWorkCleanly() {
        let (defaults, suite) = makeSuite("PrefRegistrySplitMeetingWatch")
        defer { defaults.removePersistentDomain(forName: suite) }

        // Split navigation parameterized keys
        #expect(PrefKey.splitListClosed(listKey: "sidebar.list").name == "sidebar.list.closed")
        #expect(PrefKey.splitListWidth(listKey: "sidebar.list").name == "sidebar.list.width")
        #expect(defaults.setPref(true, for: .splitListClosed(listKey: "sidebar.list")))
        #expect(defaults.setPref(320.0, for: .splitListWidth(listKey: "sidebar.list")))
        #expect(defaults.pref(.splitListClosed(listKey: "sidebar.list")))
        #expect(defaults.pref(.splitListWidth(listKey: "sidebar.list")) == 320.0)

        // MeetingAttendanceDefaults round-trip and change-guard
        MeetingAttendanceDefaults.remember(offered: true, role: .participant, defaults)
        #expect(MeetingAttendanceDefaults.cachedRole(defaults) == .participant)
        MeetingAttendanceDefaults.remember(transcriptionDefault: .hub, ready: true, defaults)
        #expect(defaults.pref(.meetingTranscriptionDefault) == .hub)
        #expect(defaults.pref(.meetingTranscriptionReady))

        // WatchDayCommandOrder monotonic timestamp acceptance
        let now = Date(timeIntervalSince1970: 1_700_000_000)
        #expect(WatchDayCommandOrder.accept(sentAt: now.timeIntervalSince1970 - 10, now: now, defaults: defaults))
        #expect(!WatchDayCommandOrder.accept(sentAt: now.timeIntervalSince1970 - 10, now: now, defaults: defaults))
        #expect(WatchDayCommandOrder.accept(sentAt: now.timeIntervalSince1970 - 5, now: now, defaults: defaults))
    }
}
