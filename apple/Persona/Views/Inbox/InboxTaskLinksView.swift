import PersonaWire
import SwiftUI
#if os(iOS)
import PersonalTodos
import TasksKernel
#endif

/// Semantic visual presentation helpers for Inbox linked-task progress and connector thread states.
nonisolated enum InboxTaskProgressPresentation {
    /// Maps a projected `TaskProgressState` to Persona's shared `StatusPalette` tone.
    static func tone(for state: TaskProgressState?) -> StatusTone? {
        switch state {
        case .waitingOnYou: StatusPalette.needsYou
        case .stuck: StatusPalette.error
        case .doneForReview: StatusPalette.unread
        case .working: StatusPalette.working
        case .unknown, nil: nil
        }
    }

    /// Localized short label for a known `TaskProgressState`; nil for unknown/absent states.
    static func label(for state: TaskProgressState?) -> String? {
        switch state {
        case .working: String(localized: "Working [Inbox Task Progress]")
        case .waitingOnYou: String(localized: "Waiting on you [Inbox Task Progress]")
        case .doneForReview: String(localized: "Ready for review [Inbox Task Progress]")
        case .stuck: String(localized: "Stuck [Inbox Task Progress]")
        case .unknown, nil: nil
        }
    }

    /// Terminal thread-state badge (`Merged` / `Closed` / `Resolved` / `Approved` / `Completed`) for connector rows and headers.
    @MainActor
    static func threadStateChip(for state: InboxConnectorThreadState?) -> (text: String, look: Chip.Look)? {
        switch state {
        case .merged:
            return (String(localized: "Merged [Inbox Thread State]"), .tint(Theme.aiTint, text: Theme.ai))
        case .closed:
            return (String(localized: "Closed [Inbox Thread State]"), .tint(Theme.danger.opacity(0.14), text: Theme.danger))
        case .resolved:
            return (String(localized: "Resolved [Inbox Thread State]"), .tone(StatusPalette.unread))
        case .approved:
            return (String(localized: "Approved [Inbox Thread State]"), .tone(StatusPalette.unread))
        case .completed:
            return (String(localized: "Completed [Inbox Thread State]"), .tone(StatusPalette.unread))
        case .open, .draft, .unknown, nil:
            return nil
        }
    }
}

/// Destination route opened from an Inbox linked task, structured follow task target, or linked personal to-do.
nonisolated enum InboxLinkedWorkRoute: Hashable, Identifiable, Sendable {
    case coreTask(id: String, manager: String?)
    case personalTodo(id: String, manager: String?)

    var id: String {
        switch self {
        case .coreTask(let id, let manager): "core::\(manager ?? "")::\(id)"
        case .personalTodo(let id, let manager): "personal::\(manager ?? "")::\(id)"
        }
    }

    var workID: String {
        switch self {
        case .coreTask(let id, _), .personalTodo(let id, _): id
        }
    }

    var manager: String? {
        switch self {
        case .coreTask(_, let manager), .personalTodo(_, let manager): manager
        }
    }
}

/// One candidate active task presented in `InboxTaskRebindSheet`.
nonisolated struct InboxRebindCandidate: Hashable, Identifiable, Sendable {
    let id: String
    let title: String
    let subtitle: String?
}

/// Pure routing & filtering helpers for linked work details and Rebind target selection.
nonisolated enum InboxLinkedWorkRouting {
    /// Checks whether a legacy local `TodoStore` entry exists AND belongs to `itemManager`, preventing cross-manager misrouting.
    static func matchesLegacyTodo(
        id: String,
        itemManager: String?,
        todos: [TodoItem],
        sameManager: (String?, String?) -> Bool
    ) -> Bool {
        let trimmed = id.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return false }
        return todos.contains { $0.id == trimmed && sameManager($0.manager, itemManager) }
    }

    /// Filters and deduplicates Rebind candidate tasks, always excluding the currently linked `excludingTaskID` and blank IDs.
    static func rebindCandidates(
        from raw: [InboxRebindCandidate],
        excludingTaskID: String
    ) -> [InboxRebindCandidate] {
        let excluded = excludingTaskID.trimmingCharacters(in: .whitespacesAndNewlines)
        var seen: Set<String> = []
        var out: [InboxRebindCandidate] = []
        for candidate in raw {
            let id = candidate.id.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !id.isEmpty, id != excluded, seen.insert(id).inserted else { continue }
            let trimmedTitle = candidate.title.trimmingCharacters(in: .whitespacesAndNewlines)
            out.append(InboxRebindCandidate(
                id: id,
                title: trimmedTitle.isEmpty ? id : trimmedTitle,
                subtitle: candidate.subtitle?.trimmingCharacters(in: .whitespacesAndNewlines)
            ))
        }
        return out
    }

    /// Filters legacy `TodoStore` items for Rebind: active only, owned by `itemManager`, excluding `.personal` to-dos
    /// (which server `/rebind` rejects with 404) and `excludingTaskID`.
    static func legacyRebindCandidates(
        from todos: [TodoItem],
        itemManager: String?,
        excludingTaskID: String,
        sameManager: (String?, String?) -> Bool
    ) -> [InboxRebindCandidate] {
        let raw = todos.compactMap { todo -> InboxRebindCandidate? in
            guard !todo.isDone,
                  todo.itemType != .personal,
                  sameManager(todo.manager, itemManager) else { return nil }
            return InboxRebindCandidate(id: todo.id, title: todo.title, subtitle: nil)
        }
        return rebindCandidates(from: raw, excludingTaskID: excludingTaskID)
    }

    #if os(iOS)
    /// Resolves TasksKernel `(scope, fallbackManager)` for an Inbox item's owner.
    /// When `roster == nil` and `itemManager` is explicitly set, binds directly to `.manager(explicit)` so
    /// `TasksKernelSession.activate()` cannot overwrite the explicit owner with the Hub's default manager.
    static func kernelScope(
        itemManager: String?,
        roster: ManagerRoster?,
        currentAssistantID: String?
    ) -> (scope: TaskScope, fallbackManager: TaskManagerID) {
        if let roster {
            let ownerID = TaskManagerID(roster.owner(itemManager))
            return (.manager(ownerID), ownerID)
        }
        let explicit = itemManager?.trimmingCharacters(in: .whitespacesAndNewlines)
        if let explicit, !explicit.isEmpty {
            let id = TaskManagerID(explicit)
            return (.manager(id), id)
        }
        let current = currentAssistantID?.trimmingCharacters(in: .whitespacesAndNewlines)
        let fallback = (current?.isEmpty == false ? current : nil) ?? ManagerRoster.assistant
        return (.all, TaskManagerID(fallback))
    }

    /// Resolves a single explicit `TaskManagerID` for Rebind candidate queries so `CoreTasksClient.list`
    /// always queries `.manager(...)` and never mixes tasks across managers via `.all`.
    static func rebindTargetManager(
        itemManager: String?,
        roster: ManagerRoster?,
        currentAssistantID: String?
    ) -> TaskManagerID {
        if let roster {
            return TaskManagerID(roster.owner(itemManager))
        }
        let explicit = itemManager?.trimmingCharacters(in: .whitespacesAndNewlines)
        if let explicit, !explicit.isEmpty {
            return TaskManagerID(explicit)
        }
        let current = currentAssistantID?.trimmingCharacters(in: .whitespacesAndNewlines)
        if let current, !current.isEmpty {
            return TaskManagerID(current)
        }
        return TaskManagerID(ManagerRoster.assistant)
    }

    /// True only when a `CoreTasksClient.list` error indicates the Hub/manager does not expose TasksKernel
    /// (HTTP 404/405/501) and may safely fall back to legacy `TodoStore`. Auth (401), server (503), and
    /// transport/network errors return `false` so they surface inline with Retry.
    static func shouldFallbackToLegacyRebindList(for error: Error) -> Bool {
        if case .http(let status, _, _) = error as? TaskRequestError {
            return status == 404 || status == 405 || status == 501
        }
        if let apiError = error as? APIError {
            return apiError.status == 404 || apiError.status == 405 || apiError.status == 501
        }
        return false
    }

    /// Preserves verbatim error text from `TaskRequestError` or `APIError` when loading Rebind candidates fails.
    static func rebindLoadErrorMessage(for error: Error) -> String {
        if case .http(_, _, let msg) = error as? TaskRequestError,
           let trimmed = msg?.trimmingCharacters(in: .whitespacesAndNewlines),
           !trimmed.isEmpty {
            return trimmed
        }
        return InboxStore.preservedTaskLinkErrorMessage(for: error)
    }
    #endif
}

/// Detail-screen projection for active structured `follow` targets, confirmed & suggested linked tasks,
/// Leader conversation deep links, linked personal to-dos, and gated task-link governance controls.
struct InboxTaskLinksView: View {
    var item: InboxItem
    var compact = false

    @Environment(AppModel.self) private var appModel
    @Environment(\.pushInboxChat) private var pushChat
    @State private var workRoute: InboxLinkedWorkRoute?
    @State private var rebindingTask: InboxLinkedTask?
    @State private var pendingAgent: SessionKey?
    @State private var actionError: String?

    private var followTarget: InboxFollowTarget? { item.activeFollowTarget }
    private var partitioned: (confirmed: [InboxLinkedTask], suggested: [InboxLinkedTask]) { item.partitionedLinkedTasks }
    private var personalTodos: [InboxLinkedPersonalTodo] {
        var seen: Set<String> = []
        return (item.linkedPersonalTodos ?? []).filter { todo in
            let id = todo.id.trimmingCharacters(in: .whitespacesAndNewlines)
            return !id.isEmpty && seen.insert(id).inserted
        }
    }
    private var canGovern: Bool {
        InboxProjectionLogic.canGovern(appModel.inboxTaskGovernanceContext(for: item.manager))
    }

    var body: some View {
        let follow = followTarget
        let confirmed = partitioned.confirmed
        let suggested = partitioned.suggested
        let todos = personalTodos
        if follow != nil || !confirmed.isEmpty || !suggested.isEmpty || !todos.isEmpty || actionError != nil {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                if let follow {
                    followTargetBanner(follow)
                }
                if !confirmed.isEmpty {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        InboxBlockTitle(title: String(localized: "Linked tasks [Inbox Task Links]"))
                        ForEach(confirmed) { task in
                            confirmedTaskCard(task)
                        }
                    }
                    .accessibilityElement(children: .contain)
                    .accessibilityIdentifier("inbox.taskLinks.confirmed")
                }
                if !suggested.isEmpty {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        InboxBlockTitle(title: String(localized: "Possibly related [Inbox Task Links]"))
                        ForEach(suggested) { task in
                            suggestedTaskCard(task)
                        }
                    }
                    .accessibilityElement(children: .contain)
                    .accessibilityIdentifier("inbox.taskLinks.suggested")
                }
                if !todos.isEmpty {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        ForEach(todos) { todo in
                            personalTodoRow(todo)
                        }
                    }
                    .accessibilityElement(children: .contain)
                    .accessibilityIdentifier("inbox.taskLinks.personalTodos")
                }
                if let actionError {
                    Label(actionError, systemImage: Theme.Icon.error)
                        .font(Theme.Font.caption)
                        .foregroundStyle(Theme.danger)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("inbox.taskLinks.error")
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .onChange(of: item.key) { _, _ in actionError = nil }
            .sheet(item: $workRoute, onDismiss: {
                guard let key = pendingAgent else { return }
                pendingAgent = nil
                InboxLineOpen.agent(key, owner: item.manager, model: appModel, push: pushChat)
            }) { route in
                InboxLinkedWorkDetailSheet(
                    route: route,
                    onOpenLegacyAgent: pushChat == nil ? nil : { key in
                        pendingAgent = key
                        workRoute = nil
                    }
                )
            }
            .sheet(item: $rebindingTask) { task in
                InboxTaskRebindSheet(item: item, task: task)
            }
        }
    }

    // MARK: - Active Follow Target (Waiting Only)

    @ViewBuilder
    private func followTargetBanner(_ target: InboxFollowTarget) -> some View {
        let titleText: String = switch target.kind {
        case .task:
            String(localized: "Waiting on task: \(target.label) [Inbox Task Links]")
        case .externalEntity:
            String(localized: "Waiting on external update: \(target.label) [Inbox Task Links]")
        }
        let checkTime = target.checkAt.map {
            InboxNow.time($0, lang: interfaceTextLocale.identifier, now: AppClock.now)
        }
        let cardContent = HStack(alignment: .top, spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.time)
                .font(Theme.Font.label)
                .foregroundStyle(StatusPalette.working.text)
                .padding(.top, Theme.Space.xxs)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(titleText)
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(.primary)
                    .fixedSize(horizontal: false, vertical: true)
                if let checkTime, !checkTime.isEmpty {
                    Text(String(localized: "Check again \(checkTime) [Inbox Task Links]"))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                if let note = target.note, !note.isEmpty {
                    Text(note)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(compact ? 2 : nil)
                }
            }
            Spacer(minLength: Theme.Space.flush)
            if case .task = target.kind {
                ThemedIcon(Theme.Icon.disclosure)
                    .font(Theme.Font.label)
                    .foregroundStyle(.tertiary)
                    .padding(.top, Theme.Space.xxs)
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control))

        if case .task(let taskID) = target.kind {
            Button { workRoute = .coreTask(id: taskID, manager: item.manager) } label: { cardContent }
                .buttonStyle(.plain)
                .accessibilityIdentifier("inbox.follow.target.task.\(taskID)")
        } else {
            cardContent
                .accessibilityIdentifier("inbox.follow.target.external")
        }
    }

    // MARK: - Confirmed Linked Task

    @ViewBuilder
    private func confirmedTaskCard(_ task: InboxLinkedTask) -> some View {
        let tone = InboxTaskProgressPresentation.tone(for: task.progressState)
        let progressLabel = InboxTaskProgressPresentation.label(for: task.progressState)
        let actions = InboxProjectionLogic.resolveActions(for: task, canGovern: canGovern)
        let busy = InboxStore.shared.isTaskLinkBusy(itemKey: item.key, taskID: task.id)
        let displayTitle = task.title.isEmpty ? task.id : task.title

        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .center, spacing: Theme.Space.sm) {
                Button { workRoute = .coreTask(id: task.id, manager: item.manager) } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.todo)
                            .font(Theme.Font.label)
                        Text(displayTitle)
                            .font(Theme.Font.secondaryStrong)
                            .lineLimit(compact ? 1 : 2)
                            .multilineTextAlignment(.leading)
                        ThemedIcon(Theme.Icon.disclosure)
                            .font(Theme.Font.label)
                            .foregroundStyle(.tertiary)
                    }
                    .foregroundStyle(Theme.accent)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("inbox.taskLink.open.\(task.id)")

                Spacer(minLength: Theme.Space.xs)

                if let progressLabel, let tone {
                    Chip(text: progressLabel, look: .tone(tone), compact: true)
                }
                if task.following {
                    Chip(text: String(localized: "Following [Inbox Task Links]"), look: .neutral, compact: true)
                }
            }

            if let statusLine = task.trimmedStatusLine {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                    if let tone {
                        Circle()
                            .fill(tone.dot)
                            .scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
                            .accessibilityHidden(true)
                    }
                    Text(statusLine)
                        .font(Theme.Font.caption)
                        .foregroundStyle(tone.map { AnyShapeStyle($0.text) } ?? AnyShapeStyle(.secondary))
                        .lineLimit(compact ? 1 : 2)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .accessibilityIdentifier("inbox.taskLink.statusLine.\(task.id)")
            }

            if task.leaderName != nil || task.leaderSessionTarget != nil {
                leaderRow(task)
            }

            if actions.canRebind || actions.canUnlink || actions.canStopFollowing {
                HStack(spacing: Theme.Space.s) {
                    if actions.canRebind {
                        governanceButton(
                            title: String(localized: "Rebind [Inbox Task Links]"),
                            symbol: Theme.Icon.link,
                            prominent: false,
                            busy: false,
                            disabled: busy
                        ) {
                            rebindingTask = task
                        }
                        .accessibilityIdentifier("inbox.taskLink.rebind.\(task.id)")
                    }
                    if actions.canStopFollowing {
                        governanceButton(
                            title: String(localized: "Stop following [Inbox Task Links]"),
                            symbol: Theme.Icon.close,
                            prominent: false,
                            busy: busy,
                            disabled: busy
                        ) {
                            Task { await performRemove(task, stopFollowing: true) }
                        }
                        .accessibilityIdentifier("inbox.taskLink.stopFollowing.\(task.id)")
                    } else if actions.canUnlink {
                        governanceButton(
                            title: String(localized: "Unlink [Inbox Task Links]"),
                            symbol: Theme.Icon.close,
                            prominent: false,
                            busy: busy,
                            disabled: busy
                        ) {
                            Task { await performRemove(task, stopFollowing: false) }
                        }
                        .accessibilityIdentifier("inbox.taskLink.unlink.\(task.id)")
                    }
                }
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("inbox.taskLink.confirmed.\(task.id)")
    }

    @ViewBuilder
    private func leaderRow(_ task: InboxLinkedTask) -> some View {
        HStack(spacing: Theme.Space.s) {
            if let name = task.leaderName {
                Chip(
                    text: String(localized: "Leader: \(name) [Inbox Task Links]"),
                    symbol: Theme.Icon.agents,
                    look: .neutral,
                    shrinks: true,
                    compact: true
                )
            }
            if let target = task.leaderSessionTarget {
                Button { openLeaderSession(target) } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.conversation)
                            .font(Theme.Font.caption)
                        Text(String(localized: "Open leader chat [Inbox Task Links]"))
                            .font(Theme.Font.captionMedium)
                            .lineLimit(1)
                        ThemedIcon(Theme.Icon.disclosure)
                            .font(Theme.Font.caption)
                    }
                    .foregroundStyle(Theme.accent)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("inbox.taskLink.leader.\(task.id)")
            }
        }
    }

    // MARK: - Suggested Linked Task

    @ViewBuilder
    private func suggestedTaskCard(_ task: InboxLinkedTask) -> some View {
        let actions = InboxProjectionLogic.resolveActions(for: task, canGovern: canGovern)
        let busy = InboxStore.shared.isTaskLinkBusy(itemKey: item.key, taskID: task.id)
        let displayTitle = task.title.isEmpty ? task.id : task.title

        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .center, spacing: Theme.Space.sm) {
                Chip(
                    text: String(localized: "Possibly related [Inbox Task Links]"),
                    look: .tone(StatusPalette.working),
                    compact: true
                )
                Button { workRoute = .coreTask(id: task.id, manager: item.manager) } label: {
                    HStack(spacing: Theme.Space.xs) {
                        Text(displayTitle)
                            .font(Theme.Font.secondary)
                            .lineLimit(compact ? 1 : 2)
                            .multilineTextAlignment(.leading)
                        ThemedIcon(Theme.Icon.disclosure)
                            .font(Theme.Font.label)
                            .foregroundStyle(.tertiary)
                    }
                    .foregroundStyle(.secondary)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("inbox.taskLink.open.\(task.id)")
                Spacer(minLength: Theme.Space.flush)
            }

            if let statusLine = task.trimmedStatusLine {
                Text(statusLine)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(compact ? 1 : 2)
            }

            if actions.canConfirm || actions.canRebind || actions.canDismiss {
                HStack(spacing: Theme.Space.s) {
                    if actions.canConfirm {
                        governanceButton(
                            title: String(localized: "Confirm [Inbox Task Links]"),
                            symbol: Theme.Icon.done,
                            prominent: true,
                            busy: busy,
                            disabled: busy
                        ) {
                            Task { await performConfirm(task) }
                        }
                        .accessibilityIdentifier("inbox.taskLink.confirm.\(task.id)")
                    }
                    if actions.canRebind {
                        governanceButton(
                            title: String(localized: "Rebind [Inbox Task Links]"),
                            symbol: Theme.Icon.link,
                            prominent: false,
                            busy: false,
                            disabled: busy
                        ) {
                            rebindingTask = task
                        }
                        .accessibilityIdentifier("inbox.taskLink.rebind.\(task.id)")
                    }
                    if actions.canDismiss {
                        governanceButton(
                            title: String(localized: "Not this [Inbox Task Links]"),
                            symbol: Theme.Icon.close,
                            prominent: false,
                            busy: busy,
                            disabled: busy
                        ) {
                            Task { await performRemove(task, stopFollowing: false) }
                        }
                        .accessibilityIdentifier("inbox.taskLink.dismiss.\(task.id)")
                    }
                }
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control))
        .overlay {
            RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                .stroke(
                    Color.secondary.opacity(0.35),
                    style: StrokeStyle(lineWidth: Theme.Size.line, dash: [Theme.Space.xs, Theme.Space.xs])
                )
                .allowsHitTesting(false)
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("inbox.taskLink.suggested.\(task.id)")
    }

    // MARK: - Personal To-do Row

    @ViewBuilder
    private func personalTodoRow(_ todo: InboxLinkedPersonalTodo) -> some View {
        Button { workRoute = .personalTodo(id: todo.id, manager: item.manager) } label: {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(todo.done ? Theme.Icon.successFilled : Theme.Icon.todo)
                    .font(Theme.Font.label)
                    .foregroundStyle(todo.done ? Theme.positive : Theme.accent)
                Text(todo.title.isEmpty ? todo.id : todo.title)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(todo.done ? .secondary : .primary)
                    .lineLimit(1)
                Spacer(minLength: Theme.Space.flush)
                ThemedIcon(Theme.Icon.disclosure)
                    .font(Theme.Font.label)
                    .foregroundStyle(.tertiary)
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control))
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("inbox.personalTodo.\(todo.id)")
    }

    // MARK: - Controls & Actions

    private func governanceButton(
        title: String,
        symbol: String,
        prominent: Bool,
        busy: Bool,
        disabled: Bool,
        perform: @escaping () -> Void
    ) -> some View {
        Button(action: perform) {
            HStack(spacing: Theme.Space.xs) {
                if busy {
                    WorkingIndicator()
                } else {
                    ThemedIcon(symbol).font(Theme.Font.caption)
                }
                Text(title).buttonLabelLine()
            }
        }
        .font(Theme.Font.captionMedium)
        .themedButton(prominent: prominent)
        .disabled(disabled)
    }

    private func openLeaderSession(_ target: InboxLeaderSessionTarget) {
        let key = appModel.inHub(SessionKey(machineID: target.machineID, sessionID: target.sessionID))
        InboxEventOpen.session(key, manager: true, owner: item.manager, model: appModel, push: pushChat)
    }

    private func performConfirm(_ task: InboxLinkedTask) async {
        actionError = nil
        Haptics.tap()
        guard let outcome = await InboxStore.shared.confirmTaskLink(task, on: item) else { return }
        if outcome.succeeded {
            Haptics.success()
            let title = task.title.isEmpty ? task.id : task.title
            appModel.toast = Toast(String(localized: "Confirmed link to “\(title)” [Inbox Task Links]"), style: .success)
        } else {
            Haptics.error()
            actionError = outcome.errorMessage
            if let msg = outcome.errorMessage, !msg.isEmpty,
               !(outcome.refreshedItem?.hasTaskLinksContent ?? item.hasTaskLinksContent) {
                appModel.toast = Toast(msg, style: .error)
            }
        }
    }

    private func performRemove(_ task: InboxLinkedTask, stopFollowing: Bool) async {
        actionError = nil
        Haptics.tap()
        guard let outcome = await InboxStore.shared.unlinkTaskLink(task, on: item) else { return }
        if outcome.succeeded {
            Haptics.success()
            let message: String
            if stopFollowing {
                message = String(localized: "Stopped following [Inbox Task Links]")
            } else if task.isSuggested {
                message = String(localized: "Dismissed suggestion [Inbox Task Links]")
            } else {
                message = String(localized: "Unlinked task [Inbox Task Links]")
            }
            appModel.toast = Toast(message, style: .success)
        } else {
            Haptics.error()
            actionError = outcome.errorMessage
            if let msg = outcome.errorMessage, !msg.isEmpty,
               !(outcome.refreshedItem?.hasTaskLinksContent ?? item.hasTaskLinksContent) {
                appModel.toast = Toast(msg, style: .error)
            }
        }
    }
}

// MARK: - Manager-Scoped Task / Personal To-do Detail Sheet (P0-3)

/// Presents the manager-scoped detail view for a linked Core Task or Personal To-do:
/// - On iOS with TasksKernel / PersonalTodos enabled, cold-reads directly by `TaskAddress(manager:id:)` / `PersonalTodoID`.
/// - On older Hubs or non-iOS targets, falls back to legacy `TodoDetailView` only after verifying `(manager, id)` ownership.
private struct InboxLinkedWorkDetailSheet: View {
    let route: InboxLinkedWorkRoute
    var onOpenLegacyAgent: ((SessionKey) -> Void)?

    @Environment(AppModel.self) private var appModel
    @Environment(\.dismiss) private var dismiss

    #if os(iOS)
    @State private var session = TasksKernelSession()
    @State private var activating = true
    #endif

    var body: some View {
        #if os(iOS)
        NavigationStack {
            iOSContent
        }
        .task(id: route) { await activateKernel() }
        .onDisappear { Task { await session.teardown() } }
        #else
        NavigationStack {
            legacyFallback
        }
        #endif
    }

    #if os(iOS)
    @ViewBuilder
    private var iOSContent: some View {
        if appModel.hub == nil || appModel.api == nil {
            legacyFallback
        } else if activating || !session.discoveryLoaded {
            VStack(spacing: Theme.Space.m) {
                RowProgress()
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .themedGroupedPage()
            .sheetDone { dismiss() }
        } else {
            switch route {
            case .coreTask(let id, _):
                if session.coreAccess.canRead,
                   session.coreStore != nil,
                   let manager = resolvedCoreManager {
                    CoreTaskDetailView(
                        address: TaskAddress(manager: manager, id: TaskID(id)),
                        session: session
                    )
                    .sheetDone { dismiss() }
                } else {
                    legacyFallback
                }
            case .personalTodo(let id, _):
                if session.personalAccess == .available,
                   let personalStore = session.personalStore {
                    PersonalTodoDetailView(
                        itemID: PersonalTodoID(id),
                        store: personalStore,
                        session: session
                    )
                    .sheetDone { dismiss() }
                } else {
                    legacyFallback
                }
            }
        }
    }

    private var resolvedCoreManager: TaskManagerID? {
        if let manager = session.resolvedManager { return manager }
        if let roster = appModel.managerRoster {
            return TaskManagerID(roster.owner(route.manager))
        }
        let explicit = route.manager?.trimmingCharacters(in: .whitespacesAndNewlines)
        if let explicit, !explicit.isEmpty { return TaskManagerID(explicit) }
        if let current = appModel.currentAssistant?.id, !current.isEmpty { return TaskManagerID(current) }
        return TaskManagerID(ManagerRoster.assistant)
    }

    private func activateKernel() async {
        activating = true
        defer { activating = false }
        guard let hub = appModel.hub, let api = appModel.api else { return }
        session.configure(.init(
            makeTransport: { _ in TasksKernelTransportAdapter.make(api: api) },
            toast: { AppModel.shared.toast = $0 }
        ))
        let roster = appModel.managerRoster
        let resolved = InboxLinkedWorkRouting.kernelScope(
            itemManager: route.manager,
            roster: roster,
            currentAssistantID: appModel.currentAssistant?.id
        )
        var names: [TaskManagerID: String] = [:]
        for entry in roster?.installed ?? [] {
            names[TaskManagerID(entry.id)] = entry.name
        }
        await session.activate(
            scopeKey: TasksKernelScopeKey(group: hub.group, config: hub.config, scope: resolved.scope),
            helloFeatures: appModel.hubFeatures,
            managerDisplayNames: names,
            fallbackManagerID: resolved.fallbackManager
        )
    }
    #endif

    @ViewBuilder
    private var legacyFallback: some View {
        if InboxLinkedWorkRouting.matchesLegacyTodo(
            id: route.workID,
            itemManager: route.manager,
            todos: TodoStore.shared.todos,
            sameManager: { appModel.sameManager($0, $1) }
        ) {
            TodoDetailView(todoID: route.workID, onOpenAgent: onOpenLegacyAgent)
                .sheetDone { dismiss() }
        } else {
            EmptyStateView(
                symbol: Theme.Icon.todo,
                title: String(localized: "Task unavailable [Inbox Task Links]"),
                message: String(localized: "This task is not loaded on this assistant yet. [Inbox Task Links]")
            )
            .themedGroupedPage()
            .sheetDone { dismiss() }
        }
    }
}

// MARK: - Rebind Target Task Picker Sheet (P1-5)

/// Lightweight target-task picker for rebinding an Inbox-to-Task association within `item.manager`.
private struct InboxTaskRebindSheet: View {
    let item: InboxItem
    let task: InboxLinkedTask

    @Environment(AppModel.self) private var appModel
    @Environment(\.dismiss) private var dismiss
    @State private var candidates: [InboxRebindCandidate] = []
    @State private var loading = true
    @State private var submittingID: String?
    @State private var errorMessage: String?

    private var sourceTitle: String {
        let trimmed = task.title.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? task.id : trimmed
    }

    var body: some View {
        NavigationStack {
            List {
                Section {
                    Text(String(localized: "Moving from “\(sourceTitle)” to a different task. [Inbox Task Links]"))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }

                if let errorMessage {
                    Section {
                        VStack(alignment: .leading, spacing: Theme.Space.s) {
                            Label(errorMessage, systemImage: Theme.Icon.error)
                                .font(Theme.Font.caption)
                                .foregroundStyle(Theme.danger)
                                .accessibilityIdentifier("inbox.taskLink.rebind.error")
                            if candidates.isEmpty && !loading {
                                Button {
                                    Task { await loadCandidates() }
                                } label: {
                                    Label(String(localized: "Retry"), systemImage: Theme.Icon.retry)
                                        .font(Theme.Font.captionMedium)
                                }
                                .themedButton()
                                .accessibilityIdentifier("inbox.taskLink.rebind.retry")
                            }
                        }
                    }
                }

                if loading || errorMessage == nil || !candidates.isEmpty {
                    Section {
                        if loading {
                            HStack(spacing: Theme.Space.s) {
                                RowProgress()
                                Text(String(localized: "Loading tasks… [Inbox Task Links]"))
                                    .font(Theme.Font.secondary)
                                    .foregroundStyle(.secondary)
                            }
                        } else if candidates.isEmpty {
                            EmptyStateView(
                                symbol: Theme.Icon.todo,
                                title: String(localized: "No other active tasks [Inbox Task Links]"),
                                message: String(localized: "There are no other active tasks on this assistant to rebind to. [Inbox Task Links]")
                            )
                        } else {
                            ForEach(candidates) { candidate in
                                Button {
                                    Task { await submitRebind(to: candidate) }
                                } label: {
                                    HStack(spacing: Theme.Space.s) {
                                        ThemedIcon(Theme.Icon.todo)
                                            .font(Theme.Font.label)
                                            .foregroundStyle(Theme.accent)
                                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                            Text(candidate.title)
                                                .font(Theme.Font.secondaryStrong)
                                                .foregroundStyle(.primary)
                                                .lineLimit(2)
                                            if let subtitle = candidate.subtitle, !subtitle.isEmpty {
                                                Text(subtitle)
                                                    .font(Theme.Font.caption)
                                                    .foregroundStyle(.secondary)
                                                    .lineLimit(1)
                                            }
                                        }
                                        Spacer(minLength: Theme.Space.flush)
                                        if submittingID == candidate.id {
                                            WorkingIndicator()
                                        } else {
                                            ThemedIcon(Theme.Icon.disclosure)
                                                .font(Theme.Font.label)
                                                .foregroundStyle(.tertiary)
                                        }
                                    }
                                    .contentShape(.rect)
                                }
                                .buttonStyle(.plain)
                                .disabled(submittingID != nil)
                                .accessibilityIdentifier("inbox.taskLink.rebind.choice.\(candidate.id)")
                            }
                        }
                    }
                }
            }
            .themedGroupedPage()
            .navigationTitle(String(localized: "Rebind to another task [Inbox Task Links]"))
            .navigationBarTitleDisplayMode(.inline)
            .sheetDone { dismiss() }
            .task(id: "\(item.key)|\(task.id)") {
                await loadCandidates()
            }
        }
    }

    private func loadCandidates() async {
        loading = true
        errorMessage = nil
        defer { loading = false }

        #if os(iOS)
        if let api = appModel.api {
            let targetManager = InboxLinkedWorkRouting.rebindTargetManager(
                itemManager: item.manager,
                roster: appModel.managerRoster,
                currentAssistantID: appModel.currentAssistant?.id
            )
            let client = CoreTasksClient(transport: TasksKernelTransportAdapter.make(api: api))
            do {
                if case .updated(let page, _) = try await client.list(scope: .manager(targetManager), filter: .active) {
                    let mapped = page.tasks
                        .filter { $0.manager == targetManager }
                        .map { summary in
                            InboxRebindCandidate(
                                id: summary.id.rawValue,
                                title: summary.title.rawValue,
                                subtitle: nil
                            )
                        }
                    candidates = InboxLinkedWorkRouting.rebindCandidates(from: mapped, excludingTaskID: task.id)
                    return
                }
            } catch {
                if Task.isCancelled || error is CancellationError { return }
                if !InboxLinkedWorkRouting.shouldFallbackToLegacyRebindList(for: error) {
                    candidates = []
                    errorMessage = InboxLinkedWorkRouting.rebindLoadErrorMessage(for: error)
                    return
                }
            }
        }
        #endif

        candidates = InboxLinkedWorkRouting.legacyRebindCandidates(
            from: TodoStore.shared.todos,
            itemManager: item.manager,
            excludingTaskID: task.id,
            sameManager: { appModel.sameManager($0, $1) }
        )
    }

    private func submitRebind(to candidate: InboxRebindCandidate) async {
        guard submittingID == nil else { return }
        submittingID = candidate.id
        errorMessage = nil
        Haptics.tap()
        defer { submittingID = nil }
        guard let outcome = await InboxStore.shared.rebindTaskLink(task, to: candidate.id, on: item) else { return }
        if outcome.succeeded {
            Haptics.success()
            appModel.toast = Toast(
                String(localized: "Rebound link to “\(candidate.title)” [Inbox Task Links]"),
                style: .success
            )
            dismiss()
        } else {
            Haptics.error()
            errorMessage = outcome.errorMessage
        }
    }
}
