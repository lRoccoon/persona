#if os(iOS)
import Foundation
import Observation
import PersonaWire
import PersonalTodos
import SwiftUI
import TasksKernel

/// View model for the `tasks_kernel` switch in **Settings › Advanced › Labs** (#23382, Refs #19908).
/// Reads and writes via `CoreTasksClient.settings(for:)` / `setExperiment(enabled:for:)` without
/// coupling to `AppModel.swift` or `Shared/APIClient.swift`.
///
/// P3 compliance: all stored property defaults and `init()` are trivial.
@Observable
@MainActor
final class TasksKernelLabModel {
    struct Deps {
        var managerID: () -> TaskManagerID?
        var makeTransport: () -> TaskTransport?
        var toast: (Toast) -> Void
    }

    private(set) var experiment: TaskKernelSettings.Experiment = .unsupported
    private(set) var loaded = false
    private(set) var loading = false
    private(set) var saving = false
    private(set) var savedNotice = false
    private(set) var errorMessage: String? = nil
    /// Turning the switch on splits To-dos (#24893, K1): Personal To-dos turns on with it and the assistant restarts,
    /// here, this saying how it goes.
    private(set) var split: SplitPhase = .idle

    enum SplitPhase: Equatable {
        case idle, starting, ready
        case failed(String)
    }

    @ObservationIgnored private var deps: Deps? = nil
    @ObservationIgnored private var loadGeneration = 0

    init() {}

    func configure(_ deps: Deps) {
        self.deps = deps
    }

    var isSupported: Bool {
        experiment != .unsupported
    }

    var isEnabled: Bool {
        experiment == .enabled
    }

    func load() async {
        guard let deps, let manager = deps.managerID(), let transport = deps.makeTransport() else {
            experiment = .unsupported
            loaded = true
            loading = false
            return
        }
        loadGeneration &+= 1
        let gen = loadGeneration
        if !loaded { loading = true }
        let client = CoreTasksClient(transport: transport)
        do {
            let settings = try await client.settings(for: manager)
            guard gen == loadGeneration else { return }
            experiment = settings.experiment
            errorMessage = nil
            loaded = true
            loading = false
        } catch {
            guard gen == loadGeneration, !(Task.isCancelled || error is CancellationError) else { return }
            loading = false
            loaded = true
            errorMessage = TasksKernelFormat.errorMessage(error)
        }
    }

    func setEnabled(_ enabled: Bool) async {
        guard !saving, isSupported, isEnabled != enabled else { return }
        guard let deps, let manager = deps.managerID(), let transport = deps.makeTransport() else { return }

        let previous = experiment
        experiment = enabled ? .enabled : .disabled
        saving = true
        savedNotice = false
        defer { saving = false }

        let client = CoreTasksClient(transport: transport)
        do {
            let updated = try await client.setExperiment(enabled: enabled, for: manager)
            experiment = updated.experiment
            errorMessage = nil
            savedNotice = true
            if enabled, updated.experiment == .enabled {
                await startSplit(PersonalTodosModuleSwitch(transport: transport, manager: manager))
            } else {
                split = .idle
            }
        } catch {
            experiment = previous
            let text = TasksKernelFormat.errorMessage(error)
            deps.toast(Toast(String(localized: "Couldn't save: \(text) [Tasks Kernel]"), style: .error))
        }
    }
}

extension TasksKernelLabModel {
    /// Personal To-dos on, the assistant restarted, waited for (`PersonalTodosStartingView`'s steps): one the owner turned
    /// off stays off (#24980), one already running needs nothing.
    func startSplit(_ moduleSwitch: PersonalTodosModuleSwitch) async {
        split = .starting
        do {
            var state = try await moduleSwitch.state()
            if state.isLoaded { return split = .ready }
            if state.disabled.contains(PersonalTodosModuleSwitch.moduleID) { return split = .idle }
            if !state.isOn { state = try await moduleSwitch.turnOn() }
            guard try await moduleSwitch.restart() else {
                return split = .failed(String(localized: "This assistant can't be restarted from here. [To-dos Split]"))
            }
            let until = ContinuousClock.now + PersonalTodosStartingView.startTimeout
            while ContinuousClock.now < until {
                try? await Task.sleep(for: PersonalTodosStartingView.startPoll)
                if Task.isCancelled { return }
                do {
                    if try await moduleSwitch.state().isLoaded { return split = .ready }
                } catch let offline where PersonalTodosStartingView.isOffline(offline) {
                    continue
                }
            }
            split = .failed(String(localized: "The assistant restarted, but Personal To-dos still isn't running. You can try again. [To-dos Split]"))
        } catch {
            split = PersonalTodosStartingView.isUnsupported(error)
                ? .failed(String(localized: "This assistant's version doesn't support Personal To-dos yet. Update the assistant, then try again. [To-dos Split]"))
                : .failed(TasksKernelFormat.errorMessage(error))
        }
    }

    /// Try Again after a failed start.
    func retrySplit() async {
        guard let deps, let manager = deps.managerID(), let transport = deps.makeTransport() else { return }
        await startSplit(PersonalTodosModuleSwitch(transport: transport, manager: manager))
    }
}

/// Independent **Settings › Advanced › Labs** section for `tasks_kernel`.
struct TasksKernelLabSection: View {
    @Environment(AppModel.self) private var app
    @State private var model = TasksKernelLabModel()

    var body: some View {
        Section {
            if !model.loaded && model.loading {
                HStack(spacing: Theme.Space.s) {
                    RowProgress()
                    Text("Loading… [Tasks Kernel]")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
            } else {
                let binding = Binding<Bool>(
                    get: { model.isEnabled },
                    set: { next in
                        guard next != model.isEnabled else { return }
                        Haptics.tap()
                        Task { await model.setEnabled(next) }
                    }
                )
                SettingsSwitchRow(
                    title: String(localized: "New To-dos: Personal To-dos and Tasks [To-dos Split]"),
                    detail: String(localized: "Off by default. Splits To-dos into Personal To-dos and Tasks, turns Personal To-dos on and restarts the assistant once (about a minute). [To-dos Split]"),
                    symbol: Theme.Icon.todo,
                    accessibilityID: "settings.labs.tasksKernel",
                    isOn: binding
                )
                .disabled(!model.isSupported || model.saving)
                .trailingProgress(model.saving)

                if let error = model.errorMessage {
                    LoadProblem(text: error)
                } else if !model.isSupported {
                    Label(String(localized: "Update this assistant to change this setting. [Tasks Kernel]"), systemImage: Theme.Icon.info)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("settings.labs.tasksKernel.unsupported")
                }

                splitStatus

                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    detailLine(
                        label: String(localized: "Applies to [Tasks Kernel]"),
                        value: String(localized: "This assistant, across your devices. [Tasks Kernel]")
                    )
                    detailLine(
                        label: String(localized: "Takes effect [Tasks Kernel]"),
                        value: String(localized: "When turned on: Personal To-dos turns on with it and the assistant restarts once, here. [To-dos Split]")
                    )
                    detailLine(
                        label: String(localized: "Going back [Tasks Kernel]"),
                        value: String(localized: "Turn this off anytime to return to the previous To-dos view. Your existing items and notes are kept. [Tasks Kernel]")
                    )
                }
                .padding(.vertical, Theme.Space.xxs)
            }
        } header: {
            SettingsHeading(String(localized: "Tasks [Tasks Kernel]"))
        }
        .task(id: scopeToken) {
            configureLiveDeps()
            await model.load()
            #if DEBUG
            // `-turnOnTasksKernel YES`: the switch turned on once loaded, as a tap would (screenshots of the split's start)
            if UserDefaults.standard.bool(forKey: "turnOnTasksKernel"), !model.isEnabled { await model.setEnabled(true) }
            #endif
        }
    }

    /// How the split goes after the switch turned on: restarting, done, or why not with Try Again.
    @ViewBuilder private var splitStatus: some View {
        switch model.split {
        case .idle:
            EmptyView()
        case .starting:
            HStack(spacing: Theme.Space.s) {
                RowProgress()
                Text("Restarting the assistant. Personal To-dos will be ready in a moment… [To-dos Split]")
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
            }
            .accessibilityIdentifier("settings.labs.tasksKernel.starting")
        case .ready:
            Label(String(localized: "Personal To-dos and Tasks are ready in the sidebar. [To-dos Split]"), systemImage: Theme.Icon.successFilled)
                .font(Theme.Font.secondary)
                .foregroundStyle(Theme.positive)
                .accessibilityIdentifier("settings.labs.tasksKernel.ready")
        case .failed(let why):
            NoticeBanner(text: why, tone: .danger, symbol: Theme.Icon.error) {
                Button(String(localized: "Try Again [To-dos Split]")) {
                    Task { await model.retrySplit() }
                }
            }
            .listRowInsets(EdgeInsets())
            .listRowBackground(Color.clear)
            .accessibilityIdentifier("settings.labs.tasksKernel.failed")
        }
    }

    private var scopeToken: String {
        let group = app.hub?.group ?? ""
        let manager = app.currentAssistant?.id ?? app.assistantManagerID ?? ManagerRoster.assistant
        return "\(group)|\(manager)|\(app.assistantSettingsRevision)|\(app.assistantSwitches)"
    }

    private func configureLiveDeps() {
        model.configure(.init(
            managerID: {
                let id = app.currentAssistant?.id ?? app.assistantManagerID ?? app.managerRoster?.defaultID ?? ManagerRoster.assistant
                return id.isEmpty ? nil : TaskManagerID(id)
            },
            makeTransport: {
                guard let api = app.api else { return nil }
                return TasksKernelTransportAdapter.make(api: api)
            },
            toast: { app.toast = $0 }
        ))
    }

    private func detailLine(label: String, value: String) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.flush) {
            Text(label)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
            Text(value)
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}
#endif
