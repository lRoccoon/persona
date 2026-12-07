import SwiftUI
import PersonaWire

/// Route to the native Terminal page (My terminals home space, #24425).
/// When `machine` is nil, `HomeTerminalView` reopens the most recently used computer and shell from
/// `HomeTerminalRecents`, or prompts to pick when multiple capable computers are available.
nonisolated struct HomeTerminalRoute: Hashable, Sendable {
    var machine: MachineRef? = nil
    var terminal: String? = nil
}

/// Native iOS/iPadOS Terminal page: one-step home-space entry, computer switcher, My terminals strip,
/// `+` new shell creation (`reuse: false`), reopen-by-default (`reuse: true`), and clear unavailable states.
struct HomeTerminalView: View {
    @Environment(AppModel.self) private var model
    var initialMachine: MachineRef? = nil
    var initialTerminal: String? = nil

    @State private var selectedMachine: MachineRef?
    @State private var selectedTerminal: String?
    @State private var recents: [HomeTerminalRecents.Entry] = []
    @State private var recentsLoaded = false
    @State private var listings: [MachineRef: HomeTerminal.ListingState] = [:]
    @State private var gone: Set<SessionKey> = []
    @State private var pendingOpen: MachineRef?
    @State private var openFailure: OpenFailure?
    @State private var autoAttempted: Set<MachineRef> = []
    @State private var renaming: TabRename.Target?
    @State private var closing: CloseShell?
    @State private var initialized = false

    private struct OpenFailure: Equatable {
        let machine: MachineRef
        let atTerminal: String?
        let message: String
        let isOutdated: Bool
        let isForbidden: Bool
        let reuse: Bool
    }

    private struct CloseShell: Identifiable, Equatable {
        let machine: MachineRef
        let shell: HomeTerminal.Shell
        let hostKind: String
        let closeTab: Bool
        var id: String { machine.path + "|" + shell.id }
    }

    var body: some View {
        let computers = model.homeTerminalComputers(including: selectedMachine ?? initialMachine)
        let ordered = HomeTerminal.orderedComputers(computers, recents: recents)
        let activeMachine = selectedMachine ?? initialMachine
        let activeTerminal = selectedTerminal ?? (selectedMachine == nil ? initialTerminal : nil)
        let resolution = HomeTerminal.resolve(
            hubSupported: model.supportsHomeTerminal,
            computers: computers,
            requestedMachine: activeMachine,
            requestedTerminal: activeTerminal,
            recents: recents,
            listings: listings,
            gone: gone
        )
        let currentRef = resolution.machine
        let currentListing = currentRef.flatMap { ref -> TerminalPanes? in
            if case .loaded(let panes) = listings[ref] { return panes }
            return nil
        }
        let homeSpace = currentListing.flatMap { HomeTerminal.space(in: $0) }
        let shells = homeSpace?.shells ?? []
        let shownKey: SessionKey? = {
            if case .show(let ref, let id) = resolution {
                return SessionKey(group: ref.group, machineID: ref.id, sessionID: id)
            }
            return nil
        }()
        let canAdd: Bool = {
            guard let ref = currentRef, pendingOpen != ref else { return false }
            switch resolution {
            case .show, .create, .closed: return true
            default: return false
            }
        }()

        VStack(spacing: Theme.Space.flush) {
            if resolution != .hubOutdated {
                topStrip(
                    computers: ordered,
                    currentRef: currentRef,
                    homeSpace: homeSpace,
                    shells: shells,
                    shownID: shownKey?.sessionID,
                    canAdd: canAdd
                )
            }
            if let shownKey, let failure = openFailure, failure.machine == shownKey.machineRef, failure.atTerminal == shownKey.sessionID {
                failureBanner(failure, computers: computers)
            }
            mainContent(resolution: resolution, computers: computers, currentListing: currentListing, shownKey: shownKey)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
        .themedPage()
        .navigationTitle(String(localized: "Terminal"))
        #if os(iOS) || os(visionOS)
        .navigationBarTitleDisplayMode(.inline)
        #endif
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                NavigationLink(value: TerminalsRoute(machine: currentRef?.path)) {
                    Label(String(localized: "homeTerminal.allTerminals", defaultValue: "All Terminals",
                                 comment: "Toolbar button on Terminal page to inspect all terminals across workspaces"),
                          systemImage: Theme.Icon.moreMenu)
                }
                .accessibilityIdentifier("home-terminal.all-terminals")
            }
        }
        .task {
            if !initialized {
                initialized = true
                selectedMachine = initialMachine
                selectedTerminal = initialTerminal
            }
            recents = await HomeTerminalRecents.shared.entries()
            recentsLoaded = true
        }
        .task(id: computers.map { "\($0.ref.path):\($0.online)" }) {
            await loadAll(computers)
        }
        .tabActiveTask(id: computers.map(\.ref.path)) {
            while !Task.isCancelled {
                do { try await Task.sleep(for: TerminalsLoad.refreshEvery) } catch { return }
                await refreshQuietly(computers)
            }
        }
        .task(id: shownKey) {
            guard let shownKey else { return }
            await HomeTerminalRecents.shared.noteShown(machine: shownKey.machineRef, terminal: shownKey.sessionID)
            recents = await HomeTerminalRecents.shared.entries()
            if openFailure?.machine == shownKey.machineRef, openFailure?.atTerminal != shownKey.sessionID {
                openFailure = nil
            }
        }
        .task(id: autoCreateKey(resolution: resolution, recentsLoaded: recentsLoaded)) {
            guard recentsLoaded, case .create(let ref) = resolution,
                  let panes = currentListing, !autoAttempted.contains(ref), pendingOpen != ref else { return }
            autoAttempted.insert(ref)
            await openShell(on: ref, listing: panes, reuse: true, atTerminal: nil)
        }
        .renameTerminalAlert($renaming) { target, newName in
            _ = Task { await renameTab(target, to: newName) }
        }
        .accessibleConfirmationDialog(
            closing.map { String(localized: "Close \"\(HomeTerminal.shellDisplayLabel($0.shell))\"?") } ?? "",
            isPresented: Binding(get: { closing != nil }, set: { if !$0 { closing = nil } }),
            titleVisibility: .visible,
            hasCancel: true,
            presenting: closing
        ) { target in
            Button(String(localized: "Close Terminal"), role: .destructive) {
                _ = Task { await closeShell(target, shells: shells, shownID: shownKey?.sessionID) }
            }
            Button("Cancel", role: .cancel) {}
        } message: { _ in
            Text("Whatever runs in it stops. This can't be undone.")
        }
    }

    // MARK: - Top Bar & My Terminals Strip

    private func topStrip(
        computers: [HomeTerminal.Computer],
        currentRef: MachineRef?,
        homeSpace: HomeTerminal.Space?,
        shells: [HomeTerminal.Shell],
        shownID: String?,
        canAdd: Bool
    ) -> some View {
        VStack(spacing: Theme.Space.flush) {
            HStack(spacing: Theme.Space.s) {
                computerSwitcher(computers: computers, currentRef: currentRef)
                Divider()
                    .frame(height: Theme.Size.icon)
                MyTerminalsStrip(
                    shells: shells,
                    selectedID: shownID,
                    isOpening: currentRef != nil && pendingOpen == currentRef,
                    onSelect: { shell in
                        guard let ref = currentRef else { return }
                        Haptics.tap()
                        selectedMachine = ref
                        selectedTerminal = shell.id
                    },
                    onRename: homeSpace.flatMap { (space) -> ((HomeTerminal.Shell) -> Void)? in
                        guard let ref = currentRef, space.host.abilities.rename else { return nil }
                        return { shell in
                            guard !shell.tabID.isEmpty else { return }
                            renaming = TabRename.Target(
                                machine: ref,
                                tabID: shell.tabID,
                                host: space.host.kind,
                                name: shell.label
                            )
                        }
                    },
                    onClose: homeSpace.flatMap { (space) -> ((HomeTerminal.Shell) -> Void)? in
                        guard let ref = currentRef, space.host.abilities.closeTab || space.host.abilities.closePane else { return nil }
                        return { shell in
                            closing = CloseShell(
                                machine: ref,
                                shell: shell,
                                hostKind: space.host.kind,
                                closeTab: space.host.abilities.closeTab && !shell.tabID.isEmpty
                            )
                        }
                    }
                )
                Button {
                    guard let ref = currentRef, case .loaded(let panes) = listings[ref] else { return }
                    Haptics.tap()
                    Task { await openShell(on: ref, listing: panes, reuse: false, atTerminal: shownID) }
                } label: {
                    ThemedIcon(Theme.Icon.add)
                        .font(Theme.Font.secondaryStrong)
                        .foregroundStyle(canAdd ? Theme.accent : .secondary)
                        .tapTargetFrame()
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(!canAdd)
                .accessibilityLabel(String(localized: "homeTerminal.new", defaultValue: "New terminal",
                                           comment: "Button to open a new shell tab in My terminals"))
                .accessibilityIdentifier("home-terminal.new")
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.xs)
            Divider()
        }
        .background(Theme.pageBackground)
    }

    private func computerSwitcher(computers: [HomeTerminal.Computer], currentRef: MachineRef?) -> some View {
        let currentName = currentRef.flatMap { ref in computers.first { $0.ref == ref }?.name }
            ?? String(localized: "homeTerminal.chooseComputer", defaultValue: "Choose a computer",
                      comment: "Computer switcher label when no computer is selected on Terminal")
        return Menu {
            ForEach(computers, id: \.ref) { computer in
                let reason = computer.ref == currentRef ? nil : HomeTerminal.computerReason(computer, listing: listings[computer.ref])
                Button {
                    Haptics.tap()
                    selectedMachine = computer.ref
                    selectedTerminal = nil
                    openFailure = nil
                    autoAttempted.remove(computer.ref)
                } label: {
                    if let reason {
                        Text(verbatim: "\(computer.name) · \(reason)")
                    } else if computer.ref == currentRef {
                        Label(computer.name, systemImage: Theme.Icon.done)
                    } else {
                        Label(computer.name, systemImage: computer.symbol)
                    }
                }
                .disabled(reason != nil)
            }
        } label: {
            HStack(spacing: Theme.Space.xs) {
                ThemedIcon(Theme.Icon.machines)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
                Text(currentName)
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(Color.primary)
                    .lineLimit(1)
                ThemedIcon(Theme.Icon.expand)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            }
            .padding(.horizontal, Theme.Space.s)
            .scaledFrame(minHeight: Theme.Size.wellS)
            .background(Theme.Fill.chip, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(computers.isEmpty)
        .accessibilityLabel(String(localized: "homeTerminal.chooseComputer", defaultValue: "Choose a computer",
                                   comment: "Computer switcher label when no computer is selected on Terminal"))
        .accessibilityIdentifier("home-terminal.computer-switcher")
    }

    private func failureBanner(_ failure: OpenFailure, computers: [HomeTerminal.Computer]) -> some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.error)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(Theme.danger)
            Text(failure.message)
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
                .lineLimit(2)
            Spacer(minLength: Theme.Space.xs)
            if !failure.isForbidden, !failure.isOutdated {
                Button(String(localized: "Retry")) {
                    guard case .loaded(let panes) = listings[failure.machine] else { return }
                    Task { await openShell(on: failure.machine, listing: panes, reuse: failure.reuse, atTerminal: failure.atTerminal) }
                }
                .font(Theme.Font.labelStrong)
                .foregroundStyle(Theme.accent)
                .lineLimit(1)
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.s)
        .background(Theme.Fill.well)
    }

    // MARK: - Main Content States

    @ViewBuilder
    private func mainContent(
        resolution: HomeTerminal.Resolution,
        computers: [HomeTerminal.Computer],
        currentListing: TerminalPanes?,
        shownKey: SessionKey?
    ) -> some View {
        if let shownKey {
            TerminalPanel(key: shownKey)
                .id(shownKey)
                .padding(.horizontal, Theme.Space.xs)
                .padding(.bottom, Theme.Space.xs)
        } else {
            stateView(resolution: resolution, computers: computers, currentListing: currentListing)
                .padding(Theme.Space.page)
        }
    }

    @ViewBuilder
    private func stateView(
        resolution: HomeTerminal.Resolution,
        computers: [HomeTerminal.Computer],
        currentListing: TerminalPanes?
    ) -> some View {
        let nameOf: (MachineRef) -> String = { ref in
            computers.first { $0.ref == ref }?.name ?? ref.id
        }
        switch resolution {
        case .hubOutdated:
            let msg = HomeTerminal.unavailableSummary(.hubOutdated, computer: "")
            EmptyStateView(symbol: Theme.Icon.terminal, title: msg.title, message: msg.detail)
        case .noComputers:
            EmptyStateView(
                symbol: Theme.Icon.machines,
                title: String(localized: "No computers"),
                message: String(localized: "homeTerminal.noComputers.detail",
                                defaultValue: "Terminal opens a shell on one of your computers. Add one to start.",
                                comment: "Empty state detail when no computers are paired")
            )
        case .noneOnline:
            EmptyStateView(
                symbol: Theme.Icon.machines,
                title: String(localized: "homeTerminal.noneOnline.title",
                              defaultValue: "None of your computers is online",
                              comment: "Empty state title when no paired computer is online"),
                message: String(localized: "homeTerminal.noneOnline.detail",
                                defaultValue: "Your terminals come back once a computer reconnects.",
                                comment: "Empty state detail when no paired computer is online")
            )
        case .noneCapable:
            EmptyStateView(
                symbol: Theme.Icon.machines,
                title: String(localized: "homeTerminal.noneCapable.title",
                              defaultValue: "None of your computers can keep terminals yet",
                              comment: "Empty state title when no online computer supports home space"),
                message: String(localized: "homeTerminal.noneCapable.detail",
                                defaultValue: "Update Persona on a computer, or set up a terminal app there, to open terminals on it.",
                                comment: "Empty state detail when no online computer supports home space")
            )
        case .reading:
            loadingState(
                title: String(localized: "homeTerminal.checking", defaultValue: "Checking your computers…",
                              comment: "Loading label while reading terminal listings across online computers"),
                retry: { _ = Task { await loadAll(computers) } }
            )
        case .pick(let refs):
            VStack(spacing: Theme.Space.l) {
                EmptyStateView(
                    symbol: Theme.Icon.machines,
                    title: String(localized: "homeTerminal.pick.title", defaultValue: "Pick a computer",
                                  comment: "Prompt title when multiple capable computers are available on first Terminal open"),
                    message: String(localized: "homeTerminal.pick.detail",
                                    defaultValue: "Terminal opens a shell there, and comes back to it next time.",
                                    comment: "Prompt detail when multiple capable computers are available on first Terminal open")
                )
                VStack(spacing: Theme.Space.s) {
                    ForEach(refs, id: \.self) { ref in
                        Button {
                            Haptics.tap()
                            selectedMachine = ref
                            selectedTerminal = nil
                        } label: {
                            Label(nameOf(ref), systemImage: Theme.Icon.machines)
                                .font(Theme.Font.bodyStrong)
                                .lineLimit(1)
                                .frame(maxWidth: .infinity)
                        }
                        .themedButton(prominent: false)
                    }
                }
            }
        case .unknown(let ref):
            let msg = HomeTerminal.unavailableSummary(.unknownComputer, computer: nameOf(ref))
            EmptyStateView(symbol: Theme.Icon.machines, title: msg.title, message: msg.detail)
        case .offline(let ref):
            let msg = HomeTerminal.unavailableSummary(.offline, computer: nameOf(ref))
            EmptyStateView(symbol: Theme.Icon.machines, title: msg.title, message: msg.detail)
        case .loading(let ref):
            let msg = HomeTerminal.unavailableSummary(.loading, computer: nameOf(ref))
            loadingState(title: msg.title, retry: { _ = Task { await loadOne(ref) } })
        case .failed(let ref, let error):
            EmptyStateView(
                symbol: Theme.Icon.error,
                title: String(localized: "homeTerminal.readFailed.title", defaultValue: "Couldn't read the terminals on \(nameOf(ref))",
                              comment: "Error title when reading a computer's terminal listing failed"),
                message: error,
                action: (title: String(localized: "Retry"), run: { _ = Task { await loadOne(ref) } })
            )
        case .unsupported(let ref, let reason):
            let msg = HomeTerminal.unavailableSummary(reason, computer: nameOf(ref))
            EmptyStateView(symbol: Theme.Icon.machines, title: msg.title, message: msg.detail)
        case .closed(let ref):
            if let failure = openFailure, failure.machine == ref {
                openFailureView(failure, computer: nameOf(ref), listing: currentListing)
            } else {
                EmptyStateView(
                    symbol: Theme.Icon.terminal,
                    title: String(localized: "homeTerminal.closed.title", defaultValue: "This terminal was closed",
                                  comment: "Empty state title after the last shell in My terminals was closed"),
                    message: String(localized: "homeTerminal.closed.detail", defaultValue: "Open a new one on \(nameOf(ref)).",
                                    comment: "Empty state detail after the last shell in My terminals was closed"),
                    action: currentListing.map { panes in
                        (title: String(localized: "homeTerminal.new", defaultValue: "New terminal",
                                       comment: "Button to open a new shell tab in My terminals"),
                         run: { _ = Task { await openShell(on: ref, listing: panes, reuse: false, atTerminal: nil) } })
                    }
                )
            }
        case .create(let ref):
            if let failure = openFailure, failure.machine == ref {
                openFailureView(failure, computer: nameOf(ref), listing: currentListing)
            } else {
                let msg = HomeTerminal.unavailableSummary(.loading, computer: nameOf(ref))
                loadingState(title: msg.title, retry: {
                    guard let panes = currentListing else { return }
                    Task { await openShell(on: ref, listing: panes, reuse: true, atTerminal: nil) }
                })
            }
        case .show:
            EmptyView()
        }
    }

    private func openFailureView(_ failure: OpenFailure, computer: String, listing: TerminalPanes?) -> some View {
        let title: String
        let detail: String
        let symbol: String
        if failure.isOutdated {
            let msg = HomeTerminal.unavailableSummary(.nodeOutdated, computer: computer)
            title = msg.title
            detail = msg.detail
            symbol = Theme.Icon.machines
        } else if failure.isForbidden {
            title = String(localized: "homeTerminal.forbidden",
                           defaultValue: "Terminals open only on a device with full access.",
                           comment: "Error title when a non-full-access device attempts to open a terminal")
            detail = ""
            symbol = Theme.Icon.locked
        } else {
            title = String(localized: "homeTerminal.openFailed.title", defaultValue: "Couldn't open a shell on \(computer)",
                           comment: "Error title when opening a home-space shell failed")
            detail = failure.message
            symbol = Theme.Icon.error
        }
        let action: (title: String, run: () -> Void)? = (!failure.isOutdated && !failure.isForbidden && listing != nil)
            ? (title: String(localized: "Retry"), run: {
                guard let listing else { return }
                Task { await openShell(on: failure.machine, listing: listing, reuse: failure.reuse, atTerminal: failure.atTerminal) }
            })
            : nil
        return EmptyStateView(symbol: symbol, title: title, message: detail, action: action)
    }

    private func loadingState(title: String, retry: @escaping () -> Void) -> some View {
        VStack(spacing: Theme.Space.m) {
            ProgressView()
            Text(title)
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
            Button(String(localized: "Retry"), action: retry)
                .font(Theme.Font.secondaryMedium)
                .foregroundStyle(Theme.accent)
                .lineLimit(1)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    // MARK: - Actions

    private func autoCreateKey(resolution: HomeTerminal.Resolution, recentsLoaded: Bool) -> String {
        guard recentsLoaded, case .create(let ref) = resolution else { return "" }
        return ref.path
    }

    private func loadAll(_ computers: [HomeTerminal.Computer]) async {
        var jobs: [TerminalsFetch.Job] = []
        for computer in computers where computer.online {
            guard let api = model.api(computer.ref.group) else {
                listings[computer.ref] = .failed(String(localized: "Not connected to this computer's hub yet"))
                continue
            }
            if listings[computer.ref] == nil { listings[computer.ref] = .loading }
            let req = TerminalsLoad.newRequest()
            jobs.append(TerminalsFetch.Job(path: computer.ref.path, request: req) {
                try await api.terminalPanes(machine: computer.ref.id, requestID: req)
            })
        }
        await TerminalsFetch.run(jobs) { job, outcome in
            let ref = MachineRef(path: job.path)
            switch outcome {
            case .answered(let panes):
                listings[ref] = .loaded(panes)
            case .failed(let error):
                listings[ref] = .failed(error.shown ?? error.localizedDescription)
            case .left:
                break
            }
        }
    }

    private func loadOne(_ ref: MachineRef) async {
        guard let api = model.api(ref.group) else {
            listings[ref] = .failed(String(localized: "Not connected to this computer's hub yet"))
            return
        }
        listings[ref] = .loading
        do {
            let panes = try await api.terminalPanes(machine: ref.id)
            listings[ref] = .loaded(panes)
        } catch {
            if !error.isCancellation {
                listings[ref] = .failed(error.shown ?? error.localizedDescription)
            }
        }
    }

    private func refreshQuietly(_ computers: [HomeTerminal.Computer]) async {
        var jobs: [TerminalsFetch.Job] = []
        for computer in computers where computer.online {
            guard case .loaded = listings[computer.ref], let api = model.api(computer.ref.group) else { continue }
            let req = TerminalsLoad.newRequest()
            jobs.append(TerminalsFetch.Job(path: computer.ref.path, request: req) {
                try await api.terminalPanes(machine: computer.ref.id)
            })
        }
        await TerminalsFetch.run(jobs) { job, outcome in
            guard case .answered(let panes) = outcome else { return }
            let ref = MachineRef(path: job.path)
            if listings[ref] != .loaded(panes) {
                listings[ref] = .loaded(panes)
            }
            if selectedMachine == ref, let current = selectedTerminal, !HomeTerminal.listsTerminal(current, in: panes) {
                let key = SessionKey(group: ref.group, machineID: ref.id, sessionID: current)
                gone.insert(key)
                Task {
                    await HomeTerminalRecents.shared.forgetTerminal(current, on: ref)
                    recents = await HomeTerminalRecents.shared.entries()
                }
            }
        }
    }

    private func openShell(on machine: MachineRef, listing: TerminalPanes, reuse: Bool, atTerminal: String?) async {
        pendingOpen = machine
        openFailure = nil
        defer { if pendingOpen == machine { pendingOpen = nil } }
        do {
            let opened = try await model.openHomeTerminal(on: machine, listing: listing, reuse: reuse)
            gone.remove(opened)
            await loadOne(machine)
            await HomeTerminalRecents.shared.noteShown(machine: machine, terminal: opened.sessionID)
            recents = await HomeTerminalRecents.shared.entries()
            selectedMachine = machine
            selectedTerminal = opened.sessionID
            Haptics.success()
        } catch let unavailable as HomeTerminal.Unavailable {
            let computerName = model.machine(machine)?.title ?? machine.id
            let msg = HomeTerminal.unavailableSummary(unavailable, computer: computerName)
            openFailure = OpenFailure(
                machine: machine,
                atTerminal: atTerminal,
                message: msg.title,
                isOutdated: unavailable == .nodeOutdated,
                isForbidden: false,
                reuse: reuse
            )
            Haptics.error()
        } catch let apiError as APIError {
            let isOutdated = apiError.status == 409 && apiError.code == "node_outdated"
            let isForbidden = apiError.status == 403
            openFailure = OpenFailure(
                machine: machine,
                atTerminal: atTerminal,
                message: apiError.shown ?? apiError.localizedDescription,
                isOutdated: isOutdated,
                isForbidden: isForbidden,
                reuse: reuse
            )
            Haptics.error()
        } catch {
            if !error.isCancellation {
                openFailure = OpenFailure(
                    machine: machine,
                    atTerminal: atTerminal,
                    message: error.shown ?? error.localizedDescription,
                    isOutdated: false,
                    isForbidden: false,
                    reuse: reuse
                )
                Haptics.error()
            }
        }
    }

    private func renameTab(_ target: TabRename.Target, to raw: String) async {
        let name = TabRename.cleaned(raw)
        guard TabRename.canSave(name, current: target.name), let api = model.api(target.machine.group) else { return }
        let before = listings[target.machine]
        if case .loaded(let panes) = before {
            listings[target.machine] = .loaded(TabRename.renamed(panes, host: target.host, tab: target.tabID, to: name))
        }
        do {
            try await api.nodeAction(machine: target.machine.id, "tabs/rename", TabRename.body(target, name: name))
            model.toast = Toast(String(localized: "Renamed to \(name)"), style: .success)
            Haptics.success()
            await loadOne(target.machine)
        } catch {
            listings[target.machine] = before
            let computerName = model.machine(target.machine)?.title ?? target.machine.id
            model.toast = Toast(TabRename.failure(error, computer: computerName), style: .error)
            Haptics.error()
        }
    }

    private func closeShell(_ target: CloseShell, shells: [HomeTerminal.Shell], shownID: String?) async {
        guard let api = model.api(target.machine.group) else { return }
        do {
            if target.closeTab {
                try await api.nodeAction(machine: target.machine.id, "tabs/close",
                                         NodeMenu.closeTabBody(tabID: target.shell.tabID, kind: target.hostKind))
            } else {
                let paneID = target.shell.id.hasPrefix("pane:") ? String(target.shell.id.dropFirst(5)) : target.shell.id
                try await api.nodeAction(machine: target.machine.id, "panes/close", ["pane": paneID])
            }
            let closedIDs = HomeTerminal.closedShellIDs(for: target.shell, in: shells, closeTab: target.closeTab)
            for id in closedIDs {
                gone.insert(SessionKey(group: target.machine.group, machineID: target.machine.id, sessionID: id))
                await HomeTerminalRecents.shared.forgetTerminal(id, on: target.machine)
            }
            recents = await HomeTerminalRecents.shared.entries()
            let affectedShown = shownID.map { closedIDs.contains($0) } ?? false
            let affectedSelected = selectedMachine == target.machine && selectedTerminal.map { closedIDs.contains($0) } ?? false
            if affectedShown || affectedSelected {
                selectedMachine = target.machine
                let activeID = (affectedShown ? shownID : nil) ?? selectedTerminal ?? target.shell.id
                if let next = HomeTerminal.nextShellAfterClosing(activeID, in: shells, closeTab: target.closeTab) {
                    selectedTerminal = next.id
                } else {
                    // Keep the closed terminal selected while marked gone so `resolve` stays in `.closed`.
                    selectedTerminal = activeID
                }
            }
            model.toast = Toast(String(localized: "Terminal closed"), style: .success)
            Haptics.success()
            await loadOne(target.machine)
        } catch {
            NodeActions.shared.fail(String(localized: "Couldn't close the terminal"), error)
        }
    }
}

/// Reusable horizontal **My terminals** shell strip adhering to the iOS Design System.
/// Shows each plain shell of the computer's home space (`role == .home`) with its optional tab number and label,
/// supporting Dynamic Type, light/dark mode, active selection, and tab context actions.
struct MyTerminalsStrip: View {
    let shells: [HomeTerminal.Shell]
    var selectedID: String? = nil
    var isOpening = false
    var onSelect: (HomeTerminal.Shell) -> Void
    var onRename: ((HomeTerminal.Shell) -> Void)? = nil
    var onClose: ((HomeTerminal.Shell) -> Void)? = nil

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.xs) {
                ForEach(shells) { shell in
                    let active = shell.id == selectedID
                    Button {
                        onSelect(shell)
                    } label: {
                        HStack(spacing: Theme.Space.xs) {
                            if let number = shell.number {
                                Text(verbatim: "\(number)")
                                    .font(Theme.Font.label.monospacedDigit())
                                    .foregroundStyle(.secondary)
                            }
                            Text(HomeTerminal.shellDisplayLabel(shell))
                                .font(active ? Theme.Font.labelStrong : Theme.Font.label)
                                .foregroundStyle(active ? Color.primary : .secondary)
                                .lineLimit(1)
                        }
                        .padding(.horizontal, Theme.Space.m)
                        .scaledFrame(minHeight: Theme.Size.wellS)
                        .background(
                            active ? Theme.card : Theme.Fill.chip,
                            in: .rect(cornerRadius: Theme.Radius.control, style: .continuous)
                        )
                        .overlay {
                            if active {
                                RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                                    .stroke(Theme.accent.opacity(0.45), lineWidth: Theme.Size.line)
                            }
                        }
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(HomeTerminal.shellDisplayLabel(shell))
                    .accessibilityAddTraits(active ? .isSelected : [])
                    .accessibilityIdentifier("my-terminals.shell.\(shell.tabID)")
                    .contextMenu {
                        if let onRename {
                            Button { onRename(shell) } label: {
                                Label("Rename… [Assistant Sidebar ec4cd0]", systemImage: Theme.Icon.edit)
                            }
                        }
                        if let onClose {
                            Button(role: .destructive) { onClose(shell) } label: {
                                Label("Close Terminal", systemImage: Theme.Icon.end)
                            }
                        }
                    }
                }
                if isOpening {
                    HStack(spacing: Theme.Space.xs) {
                        ProgressView().controlSize(.mini)
                        Text(String(localized: "homeTerminal.openingTab", defaultValue: "Opening…",
                                    comment: "Inline status chip in My terminals strip while opening a new shell"))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                    .padding(.horizontal, Theme.Space.s)
                    .scaledFrame(minHeight: Theme.Size.wellS)
                }
            }
            .padding(.vertical, Theme.Space.xxs)
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel(String(localized: "My terminals", comment: "Name of the computer's space for personal shell terminals"))
        .accessibilityIdentifier("my-terminals.strip")
    }
}
