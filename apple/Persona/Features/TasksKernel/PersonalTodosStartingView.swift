#if os(iOS)
import PersonalTodos
import SwiftUI
import TasksKernel

/// Personal To-dos' page while its module is not up, once To-dos has split (#24893): never To-dos again and never an
/// empty page. It says how far Personal To-dos is, in plain words, with the one step left — turn it on (saved, then the
/// assistant restarts) or restart the assistant — a spinner while the assistant restarts, and why, with Try Again, when
/// it does not come up. The web's Personal To-dos page says the same (`web/src/views/PersonalTodosStarting.tsx`).
struct PersonalTodosStartingView: View {
    /// The module's switch on the assistant this place shows; nil before discovery picked one.
    let moduleSwitch: PersonalTodosModuleSwitch?
    /// The module runs: the place reads what the assistant offers again, and its page takes over.
    let onUp: () -> Void

    @State private var phase = Phase.checking
    @State private var run = 0

    /// How long a restart may take before the page says it did not come up, and how often it asks meanwhile.
    static let startTimeout: Duration = .seconds(90)
    static let startPoll: Duration = .seconds(2)

    enum Phase: Equatable {
        case checking, off, restart, starting, unsupported
        case failed(String)
    }

    var body: some View {
        content
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .themedGroupedPage()
            .task(id: run) { await check() }
            .accessibilityIdentifier("tasksKernel.personal.starting")
    }

    @ViewBuilder private var content: some View {
        switch phase {
        case .checking, .starting:
            VStack(spacing: Theme.Space.m) {
                RowProgress()
                Text(phase == .checking ? String(localized: "Getting Personal To-dos ready… [To-dos Split]")
                     : String(localized: "Restarting the assistant. Personal To-dos will be ready in a moment… [To-dos Split]"))
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
            }
            .padding(Theme.Space.xl)
        case .off:
            EmptyStateView(
                symbol: Theme.Icon.todo,
                title: String(localized: "Personal To-dos isn't on yet [To-dos Split]"),
                message: String(localized: "Turning it on restarts the assistant once, which takes about a minute. [To-dos Split]"),
                action: (title: String(localized: "Turn On Personal To-dos [To-dos Split]"), run: { Task { await turnOn() } })
            )
            .padding(Theme.Space.xl)
        case .restart:
            EmptyStateView(
                symbol: Theme.Icon.todo,
                title: String(localized: "One step left: restart the assistant [To-dos Split]"),
                message: String(localized: "Personal To-dos is on and works once the assistant restarts, in about a minute. [To-dos Split]"),
                action: (title: String(localized: "Restart Assistant [To-dos Split]"), run: { Task { await restart() } })
            )
            .padding(Theme.Space.xl)
        case .unsupported:
            EmptyStateView(
                symbol: Theme.Icon.todo,
                title: String(localized: "Personal To-dos couldn't start [To-dos Split]"),
                message: String(localized: "This assistant's version doesn't support Personal To-dos yet. Update the assistant, then try again. [To-dos Split]")
            )
            .padding(Theme.Space.xl)
        case .failed(let why):
            EmptyStateView(
                symbol: Theme.Icon.error,
                title: String(localized: "Personal To-dos couldn't start [To-dos Split]"),
                message: why,
                action: (title: String(localized: "Try Again [To-dos Split]"), run: { run &+= 1 }),
                tint: Theme.caution
            )
            .padding(Theme.Space.xl)
        }
    }

    private func check() async {
        phase = .checking
        guard let moduleSwitch else { return phase = .failed(String(localized: "The assistant isn't available right now. [To-dos Split]")) }
        do {
            let state = try await moduleSwitch.state()
            if state.isLoaded { return await up() }
            phase = state.isOn ? .restart : .off
        } catch {
            if Task.isCancelled { return }
            if Self.isOffline(error) { return await waitForStart(moduleSwitch) }
            phase = Self.isUnsupported(error) ? .unsupported : .failed(TasksKernelFormat.errorMessage(error))
        }
    }

    private func turnOn() async {
        guard let moduleSwitch else { return }
        Haptics.tap()
        phase = .starting
        do {
            _ = try await moduleSwitch.turnOn()
            await restart()
        } catch {
            phase = .failed(TasksKernelFormat.errorMessage(error))
        }
    }

    private func restart() async {
        guard let moduleSwitch else { return }
        phase = .starting
        do {
            guard try await moduleSwitch.restart() else {
                return phase = .failed(String(localized: "This assistant can't be restarted from here. [To-dos Split]"))
            }
            await waitForStart(moduleSwitch)
        } catch {
            phase = .failed(TasksKernelFormat.errorMessage(error))
        }
    }

    /// Asks every `startPoll` until the restarted assistant runs Personal To-dos (offline meanwhile is the restart),
    /// saying so if it does not within `startTimeout`.
    private func waitForStart(_ moduleSwitch: PersonalTodosModuleSwitch) async {
        phase = .starting
        let until = ContinuousClock.now + Self.startTimeout
        while ContinuousClock.now < until {
            try? await Task.sleep(for: Self.startPoll)
            if Task.isCancelled { return }
            do {
                if try await moduleSwitch.state().isLoaded { return await up() }
            } catch let offline where Self.isOffline(offline) {
                continue
            } catch {
                return phase = .failed(TasksKernelFormat.errorMessage(error))
            }
        }
        phase = .failed(String(localized: "The assistant restarted, but Personal To-dos still isn't running. You can try again. [To-dos Split]"))
    }

    /// The module runs: the place reads again and its page takes over, which ends this view. Should the place still
    /// not offer it a while later, the page says so with Try Again rather than spinning on.
    private func up() async {
        phase = .starting
        onUp()
        try? await Task.sleep(for: .seconds(12))
        if !Task.isCancelled { phase = .failed(String(localized: "Personal To-dos is ready, but this page hasn't caught up yet. Try again. [To-dos Split]")) }
    }

    /// The assistant is offline: restarting.
    static func isOffline(_ error: any Error) -> Bool {
        if case .http(503, _, _) = error as? TaskRequestError { return true }
        return false
    }

    /// An assistant without the module switch (older): it answers the route as unknown.
    static func isUnsupported(_ error: any Error) -> Bool {
        guard case .http(let status, _, _) = error as? TaskRequestError else { return false }
        return status == 404 || status == 405 || status == 501
    }
}
#endif
