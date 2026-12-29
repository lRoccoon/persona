import Foundation
import PersonaWire

// Notification preferences, quiet hours, desktop presence, and translation settings wire models split from Models.swift.

/// One device's push settings, kept by the hub per device (Settings › Notifications). The timings come back from the hub's
/// hub.json "notify" so the page can say what "long" means; they are not sent back.
/// Settings › Translation as the hub keeps it with a device's prefs.
nonisolated struct TranslatePrefsBody: Codable, Equatable, Sendable {
    var enabled: Bool
    var target: String
    var mail: Bool
}

/// A desktop the hub lists in its `desktops` event (docs/protocol/protocol.md): the Mac app connected to the hub, like WeChat's
/// "WeChat for Mac is logged in", or a computer where Persona Link reports you at it (`kind: "link"`, only sent to clients that declare
/// `desktops_link`). With Phone Muted on, the Mac app mutes "Needs you" and "Agent done"; Persona Link mutes only "Needs you".
nonisolated struct DesktopDevice: Codable, Hashable, Sendable, Identifiable {
    /// Its device token's id (what Sign Out revokes); empty when it connected with the pairing token, and for Persona Link.
    var device: String
    var name: String
    var since: Date?
    /// Absent for the Mac app.
    var kind: Kind?
    /// The hub's machine id, for a Persona Link entry.
    var machineID: String?

    enum CodingKeys: String, CodingKey { case device, name, since, kind, machineID = "machine_id" }

    /// `link` is Persona Link; a kind this build doesn't know reads as `unknown` and is left out of what the app shows (`shown`).
    nonisolated enum Kind: String, Codable, UnknownFallbackEnum {
        case link, unknown

        static func unknownFallback(_ rawValue: String) -> Self { .unknown }
    }

    /// The Mac app: only an entry without `kind`.
    var isApp: Bool { kind == nil }
    var isLink: Bool { kind == .link }
    /// Only a Mac app with its own device token can be signed out from the phone.
    var canSignOut: Bool { isApp && !device.isEmpty }

    /// The entries the banner and the sheet show: Mac apps and Persona Link. A kind this build doesn't know is dropped, since
    /// neither what it mutes nor how it identifies its computer is known.
    static func shown(_ list: [DesktopDevice]) -> [DesktopDevice] { list.filter { $0.isApp || $0.isLink } }

    /// A Persona Link entry and a Mac app on the same computer stay two entries.
    var id: String {
        if isLink { return "link:" + (machineID ?? name) }
        return device.isEmpty ? "name:" + name : device
    }

    /// The banner's line. Mac apps alone keep "Persona is signed in on your Mac" (a count when several); Persona Link names the computer
    /// you're at, or counts the computers once it adds one. The hub lists each machine's Persona Link once. A Mac app has no machine
    /// id, so Persona Link counts once with a Mac app of the same name: an approximation for this line only (two Macs sharing a
    /// name count once, a Mac whose app and Persona Link go by different names twice); ids and the sheet keep every entry.
    static func bannerTitle(_ list: [DesktopDevice]) -> String {
        let apps = list.filter(\.isApp)
        let appNames = Set(apps.map(\.name))
        let links = list.filter { $0.isLink && !appNames.contains($0.name) }
        guard let only = links.first else {
            return apps.count > 1 ? String(localized: "Persona is signed in on \(apps.count) Macs") : String(localized: "Persona is signed in on your Mac")
        }
        let computers = apps.count + links.count
        return computers > 1 ? String(localized: "Using \(computers) computers") : String(localized: "Using “\(only.name)”")
    }

    /// The footer under Phone Muted. With a Mac app online the hub mutes as for the Mac app ("Needs you" and "Agent done"); with
    /// only Persona Link it mutes "Needs you" until no listed computer is in use, which with several takes every one of them.
    static func muteNote(_ list: [DesktopDevice]) -> String {
        if list.isEmpty || list.contains(where: \.isApp) {
            return String(localized: "While Persona is online on a Mac, this iPhone stops sending “Needs you” and “Agent done” notifications and the Mac alerts you instead. Reminders you asked Persona to set still come through.")
        }
        return list.count == 1
            ? String(localized: "While you're using a computer with Persona Link, this iPhone stops sending “Needs you” notifications and Persona Link shows them there. “Agent done” and reminders you asked Persona to set still come to this iPhone. Lock that computer or quit Persona Link, and this iPhone sends “Needs you” again.")
            : String(localized: "While you're using a computer with Persona Link, this iPhone stops sending “Needs you” notifications and Persona Link shows them there. “Agent done” and reminders you asked Persona to set still come to this iPhone. Lock each of these computers or quit Persona Link on it, and this iPhone sends “Needs you” again.")
    }
}

/// The body that sets Phone Muted and nothing else (APIClient.setMuteWhileDesktop).
nonisolated struct MuteWhileDesktopPut: Encodable, Sendable {
    var on: Bool
    enum CodingKeys: String, CodingKey { case on = "mute_while_desktop" }
}

/// The Live Activity's persona alone, for the prefs PUT (it merges): FleetState.look.
nonisolated struct FleetLookPut: Encodable, Sendable {
    var look: FleetLook
}

/// Whether this device has Persona's Home Screen widgets, alone (the PUT merges): the hub wakes it for them (#5721).
nonisolated struct WidgetsPut: Encodable, Sendable {
    var widgets: Bool
}

/// The managers whose pushes this device doesn't want, alone (APIClient.setMutedManagers): a write of the whole prefs
/// never carries them, so a page that saved other choices can't bring back one muted elsewhere.
nonisolated struct MutedManagersPut: Encodable, Sendable {
    var ids: [String]
    enum CodingKeys: String, CodingKey { case ids = "muted_managers" }
}

/// Quiet hours alone (APIClient.setQuietHours).
nonisolated struct QuietHoursPut: Encodable, Sendable {
    var quiet: QuietHours
}

/// This device's quiet hours (the prefs' `quiet`, docs/protocol/protocol.md): no "Agent finished" inside the window, and
/// "Needs you" without a sound. Times are "HH:MM" in `tz` (an IANA zone; empty: the user's zone the hub knows); the
/// window may cross midnight, and start = end is no window.
nonisolated struct QuietHours: Codable, Equatable, Sendable {
    var enabled = false
    var start = "23:00"
    var end = "07:00"
    var tz: String?

    enum CodingKeys: String, CodingKey { case enabled, start, end, tz }

    init(enabled: Bool = false, start: String = "23:00", end: String = "07:00", tz: String? = nil) {
        self.enabled = enabled
        self.start = start
        self.end = end
        self.tz = tz
    }

    /// Empty times (never set) take the web's defaults, 23:00 to 07:00.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        enabled = try c.decodeIfPresent(Bool.self, forKey: .enabled) ?? false
        start = (try c.decodeIfPresent(String.self, forKey: .start)).flatMap { $0.isEmpty ? nil : $0 } ?? "23:00"
        end = (try c.decodeIfPresent(String.self, forKey: .end)).flatMap { $0.isEmpty ? nil : $0 } ?? "07:00"
        tz = try c.decodeIfPresent(String.self, forKey: .tz)
    }

    /// "HH:MM" as minutes after midnight (nil: not a time).
    static func minutes(_ hhmm: String) -> Int? {
        let parts = hhmm.split(separator: ":")
        guard parts.count == 2, let h = Int(parts[0]), let m = Int(parts[1]), (0..<24).contains(h), (0..<60).contains(m) else { return nil }
        return h * 60 + m
    }

    /// Minutes after midnight as "HH:MM".
    static func clock(_ minutes: Int) -> String {
        let m = ((minutes % 1440) + 1440) % 1440
        return String(format: "%02d:%02d", m / 60, m % 60)
    }

    /// The name of the zone the times are in when it isn't `here` (they were set somewhere else); nil when it is, or
    /// when they have none.
    func elsewhere(here: TimeZone = .current, locale: Locale = .current) -> String? {
        guard let tz, !tz.isEmpty, let zone = TimeZone(identifier: tz), zone.identifier != here.identifier else { return nil }
        return zone.localizedName(for: .generic, locale: locale) ?? zone.identifier
    }

    /// Whether `date` is inside the window, read in `tz` or else in `fallback` (the hub's `activeAt`, quiethours.go):
    /// what a Mac's own banners follow while the hub sends it no pushes.
    func active(at date: Date, fallback: TimeZone = .current) -> Bool {
        guard enabled, let from = Self.minutes(start), let until = Self.minutes(end), from != until else { return false }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = tz.flatMap { $0.isEmpty ? nil : TimeZone(identifier: $0) } ?? fallback
        let c = calendar.dateComponents([.hour, .minute], from: date)
        let now = (c.hour ?? 0) * 60 + (c.minute ?? 0)
        return from < until ? (from..<until).contains(now) : now >= from || now < until
    }
}

nonisolated struct NotifyPrefs: Codable, Equatable, Sendable {
    enum Done: String, Codable, CaseIterable, Sendable { case off, long, always }
    var input: Bool = true
    /// Phone Muted (WeChat's): no pushes to this phone while a desktop app is connected (hub/desktops.go).
    var muteWhileDesktop = false
    var done: Done = .long
    /// The Fleet Live Activity on the lock screen / Dynamic Island (docs/apple/live-activity.md).
    var liveActivity: Bool = true
    /// Agent names on the lock screen activity; off, only counts.
    var lockDetails: Bool = false
    /// The compact Dynamic Island's two sides (FleetState.swift).
    var island = IslandPrefs()
    /// Settings › Translation, so the hub translates new mail before it is opened (Translator.swift). Kept as the hub sent it.
    var translate: TranslatePrefsBody?
    var longTurnSeconds: Int?
    var doneDelaySeconds: Int?
    /// The managers whose pushes this device doesn't get (docs/assistant/managers.md "Clients"); nil from a hub before
    /// per-manager switches, which then shows none. Written alone (`MutedManagersPut`), never with the rest.
    var mutedManagers: [String]?
    /// Quiet hours; nil from a hub without them, which then shows none. Written alone (`QuietHoursPut`).
    var quiet: QuietHours?

    enum CodingKeys: String, CodingKey {
        case input, done, quiet
        case mutedManagers = "muted_managers"
        case liveActivity = "live_activity", lockDetails = "lock_details", island, translate
        case muteWhileDesktop = "mute_while_desktop"
        case longTurnSeconds = "long_turn_seconds", doneDelaySeconds = "done_delay_seconds"
    }

    init(input: Bool = true, done: Done = .long, liveActivity: Bool = true, lockDetails: Bool = false, island: IslandPrefs = IslandPrefs()) {
        self.input = input
        self.done = done
        self.liveActivity = liveActivity
        self.lockDetails = lockDetails
        self.island = island
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        input = try c.decodeIfPresent(Bool.self, forKey: .input) ?? true
        done = c.decodeLossy(Done.self, forKey: .done, default: .long)
        liveActivity = try c.decodeIfPresent(Bool.self, forKey: .liveActivity) ?? true
        lockDetails = try c.decodeIfPresent(Bool.self, forKey: .lockDetails) ?? false
        island = c.decodeLossy(IslandPrefs.self, forKey: .island, default: IslandPrefs())
        longTurnSeconds = try c.decodeIfPresent(Int.self, forKey: .longTurnSeconds)
        doneDelaySeconds = try c.decodeIfPresent(Int.self, forKey: .doneDelaySeconds)
        muteWhileDesktop = try c.decodeIfPresent(Bool.self, forKey: .muteWhileDesktop) ?? false
        mutedManagers = c.decodeLossyIfPresent([String].self, forKey: .mutedManagers)
        quiet = c.decodeLossyIfPresent(QuietHours.self, forKey: .quiet)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(input, forKey: .input)
        try c.encode(done, forKey: .done)
        try c.encode(liveActivity, forKey: .liveActivity)
        try c.encode(lockDetails, forKey: .lockDetails)
        try c.encode(island, forKey: .island)
        // muteWhileDesktop, mutedManagers and quiet are not sent back: each is written alone (MuteWhileDesktopPut,
        // MutedManagersPut, QuietHoursPut).
    }

    /// Whether this device turned off the pushes of manager `id`; nil is the hub's own assistant (`assistant`), whose things
    /// the hub leaves unstamped.
    func mutes(manager id: String?) -> Bool {
        guard let muted = mutedManagers, !muted.isEmpty else { return false }
        return muted.contains(id ?? "assistant")
    }

    /// "1 min" / "90 s": how the page words a duration from the hub.
    static func duration(_ seconds: Int?) -> String {
        let s = seconds ?? 60
        if s >= 60, s % 60 == 0 { return String(localized: "\(s / 60) min [Task Views 135d12]") }
        return String(localized: "\(s) s")
    }
}
