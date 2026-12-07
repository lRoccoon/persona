#if os(iOS)
import Foundation
import PersonaWire
import PersonalTodos
import SwiftUI
import TasksKernel

/// Pure routing, formatting, and presentation helpers for TasksKernel & PersonalTodos (P4: no per-body allocations).
nonisolated enum TasksKernelRouting {
    /// Decides whether the TasksKernel UI should handle this Hub/manager scope or smoothly fall back to legacy `TodosView`.
    /// Falls back to legacy when the Hub does not advertise `tasks_contracts_v1` and Personal To-dos is not available.
    static func shouldFallbackToLegacy(core: TaskReadAccess, personal: TaskModuleAccess) -> Bool {
        if core.canRead || core == .offline { return false }
        if personal == .available { return false }
        return core == .unavailable
    }

    /// Whether the Hub's hello features already rule out `tasks_contracts_v1` before the roster request returns.
    static func helloLacksContracts(_ features: Set<String>) -> Bool {
        !features.isEmpty && !features.contains("tasks_contracts_v1") && !features.contains("module.personal-todos")
    }
}

/// Top-level surface when both Core Tasks and Personal To-dos are active.
nonisolated enum TasksKernelSurface: String, CaseIterable, Hashable, Sendable {
    case core
    case personal
}

/// Filter buckets for Personal To-dos (preserving server list order within each bucket).
nonisolated enum PersonalTodoFilter: String, CaseIterable, Hashable, Identifiable, Sendable {
    case active
    case someday
    case done

    var id: String { rawValue }

    var title: String {
        switch self {
        case .active: String(localized: "Active [Tasks Kernel]")
        case .someday: String(localized: "Someday [Tasks Kernel]")
        case .done: String(localized: "Done [Tasks Kernel]")
        }
    }
}

nonisolated enum TasksKernelFormat {
    private static let isoDateTimeStyle = Date.ISO8601FormatStyle()
    private static let shortDateStyle = Date.FormatStyle(date: .abbreviated, time: .omitted)
    private static let shortDateTimeStyle = Date.FormatStyle(date: .abbreviated, time: .shortened)

    static func civilDateString(from date: Date, calendar: Calendar = .current) -> String {
        let comps = calendar.dateComponents([.year, .month, .day], from: date)
        let y = comps.year ?? 1970
        let m = comps.month ?? 1
        let d = comps.day ?? 1
        return String(format: "%04d-%02d-%02d", y, m, d)
    }

    static func parseCivilDate(_ string: String, calendar: Calendar = .current) -> Date? {
        let parts = string.split(separator: "-")
        guard parts.count == 3,
              let y = Int(parts[0]),
              let m = Int(parts[1]),
              let d = Int(parts[2]) else {
            return nil
        }
        var comps = DateComponents()
        comps.calendar = calendar
        comps.year = y
        comps.month = m
        comps.day = d
        return comps.date
    }

    static func rfc3339String(from date: Date) -> String {
        date.formatted(isoDateTimeStyle)
    }

    static func shortTimestamp(_ isoString: String) -> String {
        guard let date = JSON.parseDate(isoString) else { return "" }
        return shortDateTime(date)
    }

    static func shortDateTime(_ date: Date) -> String {
        date.formatted(shortDateTimeStyle)
    }

    static func shortDate(_ date: Date) -> String {
        date.formatted(shortDateStyle)
    }

    static func phaseTitle(_ phase: CoreTaskPhase) -> String {
        switch phase {
        case .idle: String(localized: "Idle [Tasks Kernel]")
        case .working: String(localized: "Working [Tasks Kernel]")
        case .waiting: String(localized: "Waiting [Tasks Kernel]")
        case .needsYou: String(localized: "Needs You [Tasks Kernel]")
        case .pendingReview: String(localized: "Pending Review [Tasks Kernel]")
        case .done: String(localized: "Done [Tasks Kernel]")
        case .cancelled: String(localized: "Cancelled [Tasks Kernel]")
        case .unknown: String(localized: "Unknown [Tasks Kernel]")
        }
    }

    /// The status chip's words (#24266): why an idle task is idle when the hub says, so work an Agent already did does
    /// not read "Idle"; else the phase. A task nobody has started, an older hub (no `idle`) and a reason this build does
    /// not know keep the phase's word. Each reason uses the words iOS already has for it.
    static func statusTitle(_ summary: TaskSummary) -> String {
        guard summary.phase == .idle, let idle = summary.idle else { return phaseTitle(summary.phase) }
        switch idle.reason {
        case .queued: return String(localized: "Queued [Tasks Kernel]")
        case .startFailed: return String(localized: "Didn't Start")
        case .finished: return StateName.followUp.text
        case .stopped: return String(localized: "Nobody is working on this")
        case .computerOffline: return String(localized: "Computer Offline [Tasks Kernel]")
        case .notStarted, .unknown: return phaseTitle(summary.phase)
        }
    }

    static func phaseTone(_ phase: CoreTaskPhase) -> StatusTone {
        switch phase {
        case .needsYou: StatusPalette.needsYou
        case .working: StatusPalette.working
        case .waiting: StatusPalette.backgroundWaiting
        case .pendingReview: StatusPalette.unread
        case .done: StatusPalette.unread
        case .cancelled, .idle, .unknown: StatusPalette.idle
        }
    }

    static func phaseSymbol(_ phase: CoreTaskPhase) -> String {
        switch phase {
        case .needsYou: Theme.Icon.needsYou
        case .working: Theme.Icon.working
        case .waiting: Theme.Icon.time
        case .pendingReview: Theme.Icon.supervised
        case .done: Theme.Icon.successFilled
        case .cancelled: Theme.Icon.end
        case .idle, .unknown: Theme.Icon.dot
        }
    }

    static func isTerminal(_ phase: CoreTaskPhase) -> Bool {
        phase == .done || phase == .cancelled
    }

    static func filterTitle(_ filter: CoreTaskFilter) -> String {
        switch filter {
        case .active: String(localized: "Active [Tasks Kernel]")
        case .needsYou: String(localized: "Needs You [Tasks Kernel]")
        case .closed: String(localized: "Closed [Tasks Kernel]")
        case .all: String(localized: "All [Tasks Kernel]")
        }
    }

    static func waitSummary(_ wait: CoreTaskWait?) -> String? {
        guard let wait else { return nil }
        if let reason = wait.reason?.rawValue.trimmingCharacters(in: .whitespacesAndNewlines), !reason.isEmpty {
            return reason
        }
        return waitKindTitle(wait.kind)
    }

    static func waitKindTitle(_ kind: TaskWaitKind) -> String {
        switch kind {
        case .user: String(localized: "Waiting for you [Tasks Kernel]")
        case .external: String(localized: "Waiting on external event [Tasks Kernel]")
        case .dependency: String(localized: "Waiting on dependency [Tasks Kernel]")
        case .date: String(localized: "Scheduled [Tasks Kernel]")
        case .agent: String(localized: "Waiting on agent [Tasks Kernel]")
        case .usageLimit: String(localized: "Waiting on usage limit [Tasks Kernel]")
        case .parked: String(localized: "Parked [Tasks Kernel]")
        case .unknown: String(localized: "Waiting [Tasks Kernel]")
        }
    }

    static func timelineTitle(_ kind: CoreTaskTimeline.Kind) -> String {
        switch kind {
        case .created: String(localized: "Created [Tasks Kernel]")
        case .started: String(localized: "Started [Tasks Kernel]")
        case .delivered: String(localized: "Delivered [Tasks Kernel]")
        case .closed: String(localized: "Closed [Tasks Kernel]")
        case .cancelled: String(localized: "Cancelled [Tasks Kernel]")
        case .reopened: String(localized: "Reopened [Tasks Kernel]")
        case .unknown(let raw): raw
        }
    }

    static func timelineSymbol(_ kind: CoreTaskTimeline.Kind) -> String {
        switch kind {
        case .created: Theme.Icon.add
        case .started: Theme.Icon.working
        case .delivered: Theme.Icon.concluded
        case .closed: Theme.Icon.successFilled
        case .cancelled: Theme.Icon.end
        case .reopened: Theme.Icon.restoreShelved
        case .unknown: Theme.Icon.info
        }
    }

    static func criterionTitle(_ state: String) -> String {
        switch state {
        case "met": String(localized: "Met [Tasks Kernel]")
        case "not_met": String(localized: "Not Met [Tasks Kernel]")
        case "dropped": String(localized: "Dropped [Tasks Kernel]")
        default: String(localized: "Pending [Tasks Kernel]")
        }
    }

    static func criterionSymbol(_ state: String) -> String {
        switch state {
        case "met": Theme.Icon.successFilled
        case "not_met": Theme.Icon.unmet
        case "dropped": Theme.Icon.notChecked
        default: Theme.Icon.time
        }
    }

    static func personalDueBadge(_ item: PersonalTodoItem) -> String? {
        if let dueAt = item.dueAt {
            return shortDateTime(dueAt)
        }
        if let dueDate = item.dueDate, !dueDate.isEmpty {
            if let date = parseCivilDate(dueDate) {
                return shortDate(date)
            }
            return dueDate
        }
        return nil
    }

    static func isPersonalDone(_ item: PersonalTodoItem) -> Bool {
        item.doneAt != nil
    }

    static func isPersonalSomeday(_ item: PersonalTodoItem, now: Date = .now) -> Bool {
        guard let until = item.somedayUntil else { return false }
        return until > now
    }

    static func filteredPersonalItems(
        _ items: [PersonalTodoItem],
        filter: PersonalTodoFilter,
        now: Date = .now
    ) -> [PersonalTodoItem] {
        items.filter { item in
            switch filter {
            case .done:
                isPersonalDone(item)
            case .someday:
                !isPersonalDone(item) && isPersonalSomeday(item, now: now)
            case .active:
                !isPersonalDone(item) && !isPersonalSomeday(item, now: now)
            }
        }
    }

    static func personalCounts(_ items: [PersonalTodoItem], now: Date = .now) -> (active: Int, someday: Int, done: Int) {
        var active = 0
        var someday = 0
        var done = 0
        for item in items {
            if isPersonalDone(item) {
                done += 1
            } else if isPersonalSomeday(item, now: now) {
                someday += 1
            } else {
                active += 1
            }
        }
        return (active, someday, done)
    }

    /// Plain-language error copy for everyday users (Super Rule 4 & 5).
    static func errorMessage(_ error: any Error) -> String {
        if let taskError = error as? TaskRequestError {
            switch taskError {
            case .revisionConflict:
                return String(localized: "This task changed elsewhere. Refresh before saving again. [Tasks Kernel]")
            case .revisionUnavailable:
                return String(localized: "Couldn't verify the latest task version. Refresh and try again. [Tasks Kernel]")
            case .writeInProgress:
                return String(localized: "Another change is still saving. Wait a moment and try again. [Tasks Kernel]")
            case .invalidRevisionScope:
                return String(localized: "This change doesn't match the selected assistant. Refresh and try again. [Tasks Kernel]")
            case .invalidURL, .invalidResponse:
                return String(localized: "Received an unexpected response from the hub. [Tasks Kernel]")
            case .http(let status, let code, let message):
                if status == 404, code == "task_not_found" {
                    return String(localized: "This task is no longer available. [Tasks Kernel]")
                }
                if status == 409, code == "tasks_contracts_unavailable" {
                    return String(localized: "Core Tasks isn't enabled on this assistant. [Tasks Kernel]")
                }
                if status == 409 {
                    if let message, !message.isEmpty { return message }
                    return String(localized: "This item changed elsewhere. Refresh and try again. [Tasks Kernel]")
                }
                if let message, !message.isEmpty { return message }
                return HTTPURLResponse.localizedString(forStatusCode: status)
            }
        }
        if let localized = (error as? LocalizedError)?.errorDescription, !localized.isEmpty {
            return localized
        }
        return error.localizedDescription
    }
}

extension TaskSummary {
    nonisolated var taskAddress: TaskAddress { TaskAddress(self) }
}
#endif
