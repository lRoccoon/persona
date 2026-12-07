import Foundation

nonisolated enum BackgroundCommandTiming {
    static func elapsed(from start: Date, to now: Date) -> String {
        let s = max(0, Int(now.timeIntervalSince(start)))
        if s < 60 { return String(localized: "\(s) s") }
        if s < 3600 { return String(localized: "\(s / 60)m \(s % 60)s") }
        return String(localized: "\(s / 3600)h \(s % 3600 / 60)m [Session Panes c667a6]")
    }

    /// Like Web, use whole minutes, then hours up to two days, then days. Clock skew can read as one minute.
    static func quiet(since: Date, now: Date) -> String {
        let minutes = Int(max(1, now.timeIntervalSince(since) / 60))
        if minutes < 60 { return String(localized: "Background commands quiet for \(minutes) min") }
        if minutes < 2880 { return String(localized: "Background commands quiet for \(minutes / 60) hr") }
        return String(localized: "Background commands quiet for \(minutes / 1440) days")
    }
}
