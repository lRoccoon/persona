import Foundation

// MARK: - Centralized PrefKey Registry
//
// Strongly typed `UserDefaults` preference keys shared across Apple targets (`Persona`, `PersonaWatch`,
// `PersonaVision`, `PersonaShare`, and tests). Registering keys here removes duplicate raw string literals,
// centralizes defaults, and enables change-guarded writes via `UserDefaults.setPref(_:for:)` and `@StoredValue(.key)`
// (#48987).

nonisolated extension PrefKey where Value == String {
    // MARK: Inbox
    static let inboxSource = PrefKey("inbox.source", default: "")
    static let inboxKind = PrefKey("inbox.kind", default: "")
    static let inboxFolder = PrefKey("inbox.folder", default: "")
    static let inboxGrouping = PrefKey("inbox.grouping", default: "")
    static let inboxFolds = PrefKey("inbox.folds", default: "")

    // MARK: New Chat
    static let newChatMachine = PrefKey("newChat.machine", default: "")
    static func newChatCwd(machine: String) -> PrefKey<String> { PrefKey("cwd.\(machine)", default: "") }
    static func newChatLauncher(machine: String) -> PrefKey<String> { PrefKey("launcher.\(machine)", default: "") }
    static func newChatMode(machine: String) -> PrefKey<String> { PrefKey("mode.\(machine)", default: "") }
    static func newChatEffort(machine: String) -> PrefKey<String> { PrefKey("effort.\(machine)", default: "") }

    // MARK: Translation
    static let translationTarget = PrefKey("translate.target", default: "zh-Hans")
    static let translationChats = PrefKey("translate.larkChats", default: "")
}

nonisolated extension PrefKey where Value == String? {
    // MARK: New Chat (optional lookup)
    static func newChatCwdOptional(machine: String) -> PrefKey<String?> { PrefKey("cwd.\(machine)") }
    static func newChatLauncherOptional(machine: String) -> PrefKey<String?> { PrefKey("launcher.\(machine)") }

    // MARK: Meeting Attendance
    static let meetingAttendee = PrefKey("recording.meeting.attendee")
    static let meetingAttendeeTitle = PrefKey("recording.meeting.attendeeTitle")

    #if DEBUG
    // MARK: Inbox DEBUG launch arguments
    static let debugInboxHistoryFocus = PrefKey("inboxHistoryFocus")
    static let debugOpenInboxRule = PrefKey("openInboxRule")
    static let debugOpenInboxItem = PrefKey("openInboxItem")
    static let debugShowInboxSection = PrefKey("showInboxSection")
    static let debugShowInboxJump = PrefKey("showInboxJump")
    static let debugOpenInboxAsk = PrefKey("openInboxAsk")
    static let debugShowInboxAction = PrefKey("showInboxAction")

    // MARK: New Chat DEBUG launch arguments
    static let debugOpenNewAgentAttachments = PrefKey("openNewAgentAttachments")
    static let debugShowLauncherHelp = PrefKey("showLauncherHelp")
    #endif
}

nonisolated extension PrefKey where Value == Bool {
    // MARK: Translation
    static let translationEnabled = PrefKey("translate.enabled", default: false)
    static let translationMail = PrefKey("translate.mail", default: true)

    // MARK: Split Navigation
    static func splitListClosed(listKey: String) -> PrefKey<Bool> { PrefKey("\(listKey).closed", default: false) }

    // MARK: Recording All-Day Audio Sync
    static let recordingDayAudioUpload = PrefKey("recording.day.audioUpload", default: false)
    static let recordingDayAudioWiFiOnly = PrefKey("recording.day.audioWiFiOnly", default: true)
    static let recordingDayAudioStagingSupported = PrefKey("recording.day.audioStagingSupported", default: false)

    // MARK: Phone Access
    static let phoneAuthHealthAsked = PrefKey("phoneAuth.health.asked", default: false)

    // MARK: Meeting Attendance
    static let meetingOffered = PrefKey("recording.meeting.offered", default: false)
    static let meetingEcho = PrefKey("recording.meeting.echo", default: false)
    static let meetingConversation = PrefKey("recording.meeting.conversation", default: false)
    static let meetingPhotos = PrefKey("recording.meeting.photos", default: false)
    static let meetingLiveView = PrefKey("recording.meeting.liveView", default: false)
    static let meetingHighlights = PrefKey("recording.meeting.highlights", default: false)
    static let meetingNotes = PrefKey("recording.meeting.notes", default: false)
    static let meetingTranscription = PrefKey("recording.meeting.transcription", default: false)
    static let meetingTranscriptionReady = PrefKey("recording.meeting.transcriptionReady", default: false)
    static let meetingTranscriptionWiFiOnly = PrefKey("recording.meeting.transcriptionWiFiOnly", default: false)

    #if DEBUG
    // MARK: Inbox DEBUG launch arguments
    static let debugShowInboxHistory = PrefKey("showInboxHistory", default: false)
    static let debugShowInboxMutes = PrefKey("showInboxMutes", default: false)
    static let debugShowInboxRules = PrefKey("showInboxRules", default: false)
    static let debugOpenInboxFirst = PrefKey("openInboxFirst", default: false)
    static let debugShowInboxPickedDone = PrefKey("showInboxPickedDone", default: false)
    static let debugShowInboxDue = PrefKey("showInboxDue", default: false)
    static let debugShowInboxMerge = PrefKey("showInboxMerge", default: false)
    static let debugShowInboxTodo = PrefKey("showInboxTodo", default: false)
    static let debugShowInboxDone = PrefKey("showInboxDone", default: false)
    static let debugShowInboxDoneFolded = PrefKey("showInboxDoneFolded", default: false)
    static let debugShowInboxPickGroups = PrefKey("showInboxPickGroups", default: false)

    // MARK: New Chat DEBUG launch arguments
    static let debugOpenLauncherPicker = PrefKey("openLauncherPicker", default: false)
    static let debugShowNewAgentPrompt = PrefKey("showNewAgentPrompt", default: false)

    // MARK: Split Navigation DEBUG launch arguments
    static let debugShowSidebarCollapseOverlay = PrefKey("showSidebarCollapseOverlay", default: false)
    static let debugOpenSidebar = PrefKey("openSidebar", default: false)
    #endif
}

nonisolated extension PrefKey where Value == Double {
    // MARK: Split Navigation
    static func splitListWidth(listKey: String) -> PrefKey<Double> { PrefKey("\(listKey).width", default: 0) }

    // MARK: Watch Sync
    static let watchDayCommandAt = PrefKey("recording.dayCommandAt", default: 0)
}

nonisolated extension PrefKey where Value == Int? {
    #if DEBUG
    static let debugShowInboxPicked = PrefKey("showInboxPicked")
    #endif
}

nonisolated extension PrefKey where Value == Double? {
    #if DEBUG
    static let debugInboxJumpWait = PrefKey("inboxJumpWait")
    #endif
}

nonisolated extension PrefKey where Value == MeetingAttendance {
    static let meetingDefaultRole = PrefKey("recording.meeting.defaultRole", default: .off)
}

nonisolated extension PrefKey where Value == MeetingTranscriptionMode {
    static let meetingTranscriptionDefault = PrefKey("recording.meeting.transcriptionDefault", default: .device)
}
