import Foundation
import PersonaWire

/// When something happened, the one way every screen says it (`docs/design/DESIGN_SYSTEM.md` "5.8 Times",
/// `spec/fixtures/time-rule`): within today "Just now", whole minutes, then whole hours; before today the date, with
/// the year when it is not this year. Days split by the calendar in the device's time zone, never by 24 hours, so a
/// day's records all read alike. The exact time is for the long-press and the VoiceOver label (`exact`). Times ahead (a
/// deadline, a next run) say how long is left (`ahead`); durations are not covered.
enum WhenText {
    /// How a moment reads, before it is put into words: what `spec/fixtures/time-rule` pins.
    enum Form: Equatable, Sendable {
        case justNow
        case minutes(Int)
        case hours(Int)
        /// The local calendar date; `showsYear` when its year is not now's.
        case date(showsYear: Bool)
    }

    /// The form of `date` seen at `now`. Under 45 seconds is Just now, minutes and hours round to the nearest (59.5
    /// minutes is 1 hour, not 60 minutes) and today's hours stop at 23. A time later today than `now` (another
    /// computer's clock) is Just now; any other day, before or after, is its date.
    nonisolated static func form(of date: Date, now: Date, calendar: Calendar) -> Form {
        guard calendar.isDate(date, inSameDayAs: now) else {
            return .date(showsYear: calendar.component(.year, from: date) != calendar.component(.year, from: now))
        }
        let seconds = now.timeIntervalSince(date).rounded()
        if seconds < 45 { return .justNow }
        let minutes = Int((seconds / 60).rounded())
        if minutes < 60 { return .minutes(minutes) }
        return .hours(min(23, Int((seconds / 3600).rounded())))
    }

    /// "Just now", "18 min. ago", "3 hr. ago", "Dec 4", "Dec 30, 2025". In the app's language, or in `locale`'s (tests
    /// say all three).
    static func text(_ date: Date, now: Date = AppClock.now, calendar: Calendar = .autoupdatingCurrent,
                     locale: Locale? = nil) -> String {
        let formatting = locale ?? .interface
        switch form(of: date, now: now, calendar: calendar) {
        case .justNow:
            guard let locale else { return String(localized: "Just now") }
            var resource = LocalizedStringResource("Just now")
            resource.locale = locale
            return String(localized: resource)
        case .minutes(let n):
            return relative(formatting, calendar).localizedString(from: DateComponents(minute: -n))
        case .hours(let n):
            return relative(formatting, calendar).localizedString(from: DateComponents(hour: -n))
        case .date(let showsYear):
            let style = Date.FormatStyle(date: .omitted, time: .omitted, locale: formatting, calendar: calendar,
                                         timeZone: calendar.timeZone)
            return showsYear ? date.formatted(style.year().month(.abbreviated).day())
                : date.formatted(style.month(.abbreviated).day())
        }
    }

    /// `text` for a date that may be missing or a placeholder (the zero dates some rows carry): "" for those. The app's
    /// rows, titles and lists say every past moment through this, not `Fmt.relative` ("Yesterday", a weekday, a clock
    /// time: what 5.8 replaced), which stays only for the targets that cannot see this file (the watch, widgets, the
    /// share extension, modules; `scripts/test/test_apple_when_text.py`).
    static func text(of date: Date?, now: Date = AppClock.now) -> String {
        guard let date, date.isMeaningful else { return "" }
        return text(date, now: now)
    }

    /// The exact time, to the minute ("Dec 4, 2026 at 2:41 PM"). The long-press shows it and VoiceOver reads it in place
    /// of the short text.
    nonisolated static func exact(_ date: Date, calendar: Calendar = .autoupdatingCurrent, locale: Locale? = nil) -> String {
        date.formatted(Date.FormatStyle(date: .abbreviated, time: .shortened, locale: locale ?? .interface,
                                        calendar: calendar, timeZone: calendar.timeZone))
    }

    /// How long until a moment ahead ("in 2 hr."), for a time that asks the owner to act or to wait: a decision's
    /// deadline, how long a question is kept, when an allowance resets (the owner chose this on 2026-12-06; a span kept
    /// for the long term says its date instead). A moment already past, or none, reads empty.
    nonisolated static func ahead(_ date: Date?, now: Date = .now) -> String {
        guard let date, date.isMeaningful, date > now else { return "" }
        // `RelativeDateTimeFormatter` is not Sendable, so a shared one cannot be read from here (off the main actor).
        let formatter = RelativeDateTimeFormatter() // perf-ok: a quota line, drawn once in a while, never per row
        formatter.unitsStyle = .short
        return formatter.localizedString(for: date, relativeTo: now)
    }

    /// One relative formatter per language and calendar, made once, so a row's `body` never builds one (performance P4).
    private static var formatters: [String: RelativeDateTimeFormatter] = [:]

    private static func relative(_ locale: Locale, _ calendar: Calendar) -> RelativeDateTimeFormatter {
        let key = "\(locale.identifier)|\(calendar.identifier)|\(calendar.timeZone.identifier)"
        if let cached = formatters[key] { return cached }
        let f = RelativeDateTimeFormatter() // perf-ok: made once per language and calendar, kept in `formatters`
        f.locale = locale
        f.calendar = calendar
        f.unitsStyle = .short
        formatters[key] = f
        return f
    }
}
