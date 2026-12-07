import Foundation
import PersonaWire

/// The Terminal entry for people who use shells on their computers. The node identifies the home space and the hub
/// chooses which shell to reuse. These helpers project the listing for the client (docs/integrations/terminal.md).
nonisolated enum HomeTerminal {
    static let feature = "pane_home_space"

    enum Unavailable: Error, Equatable {
        case hubOutdated, unknownComputer, offline, loading, nodeOutdated, otherEngine, noEngine
    }

    enum Availability: Equatable, Sendable {
        case ready
        case unavailable(Unavailable)
    }

    /// As in the web's home-terminal.ts, a host can be ready before the first shell creates the space.
    static func availability(features: Set<String>, online: Bool?, listing: TerminalPanes?) -> Availability {
        guard features.contains(feature) else { return .unavailable(.hubOutdated) }
        guard let online else { return .unavailable(.unknownComputer) }
        guard online else { return .unavailable(.offline) }
        guard let listing else { return .unavailable(.loading) }
        if listing.hosts.contains(where: { $0.reported?.homeSpace == true }) { return .ready }
        let tabHosts = listing.hosts.filter(\.newTab)
        if tabHosts.contains(where: { $0.kind.isEmpty || $0.kind == MachineEngine.herdr.rawValue }) {
            return .unavailable(.nodeOutdated)
        }
        return .unavailable(tabHosts.isEmpty ? .noEngine : .otherEngine)
    }

    struct Shell: Identifiable, Equatable, Sendable {
        /// The `pane:` address the terminal stream opens.
        let id: String
        let tabID: String
        let number: Int?
        let label: String
        let title: String
    }

    struct Space: Sendable {
        let host: TerminalPanes.Host
        let workspace: TerminalPanes.Workspace

        /// The remembered terminal can be an Agent started in the home space.
        func containsTerminal(_ id: String) -> Bool {
            host.panes.contains { $0.workspaceID == workspace.id && ($0.terminal == id || $0.sessionID == id) }
        }

        /// Only plain shells go in the strip. Tab numbers give its order, then tab and pane IDs for split panes.
        var shells: [Shell] {
            let tabs = Dictionary(host.tabs.filter { $0.workspaceID == workspace.id }.map { ($0.id, $0) },
                                  uniquingKeysWith: { first, _ in first })
            let panes = host.panes.filter {
                $0.workspaceID == workspace.id && ($0.agent ?? "").isEmpty
                    && ($0.sessionID ?? "").isEmpty && ($0.agentSession ?? "").isEmpty
            }
            return panes.sorted { a, b in
                let aNumber = tabs[a.tabID]?.number ?? Int.max
                let bNumber = tabs[b.tabID]?.number ?? Int.max
                if aNumber != bNumber { return aNumber < bNumber }
                let tabOrder = a.tabID.compare(b.tabID, options: .numeric)
                if tabOrder != .orderedSame { return tabOrder == .orderedAscending }
                return HomeTerminal.paneNumber(a.pane) < HomeTerminal.paneNumber(b.pane)
            }.map { pane in
                let tab = tabs[pane.tabID]
                let title = pane.title?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                let foreground = pane.foreground?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                let details = [title, foreground == title ? "" : foreground].filter { !$0.isEmpty }
                return Shell(id: pane.terminal, tabID: pane.tabID, number: tab?.number,
                             label: tab.flatMap { $0.label.isEmpty ? nil : $0.label } ?? title,
                             title: details.joined(separator: " · "))
            }
        }
    }

    static func space(in listing: TerminalPanes) -> Space? {
        for host in listing.hosts {
            if let workspace = host.workspaces.first(where: { $0.role == .home }) {
                return Space(host: host, workspace: workspace)
            }
        }
        return nil
    }

    struct Computer: Equatable, Sendable {
        let ref: MachineRef
        let name: String
        let symbol: String
        let online: Bool
        let supportsHomeSpace: Bool
    }

    enum ListingState: Equatable, Sendable {
        case loading
        case loaded(TerminalPanes)
        case failed(String)
    }

    enum Resolution: Equatable, Sendable {
        case hubOutdated
        case noComputers
        case noneOnline
        case reading
        case noneCapable
        case pick([MachineRef])
        case unknown(MachineRef)
        case offline(MachineRef)
        case loading(MachineRef)
        case failed(MachineRef, String)
        case unsupported(MachineRef, Unavailable)
        case show(MachineRef, String)
        case create(MachineRef)
        case closed(MachineRef)

        var machine: MachineRef? {
            switch self {
            case .unknown(let ref), .offline(let ref), .loading(let ref), .failed(let ref, _),
                 .unsupported(let ref, _), .show(let ref, _), .create(let ref), .closed(let ref):
                return ref
            case .hubOutdated, .noComputers, .noneOnline, .reading, .noneCapable, .pick:
                return nil
            }
        }
    }

    struct StatusMessage: Equatable, Sendable {
        let title: String
        let detail: String
    }

    static func isOffered(features: Set<String>) -> Bool {
        features.contains(feature)
    }

    static func listsTerminal(_ id: String, in listing: TerminalPanes) -> Bool {
        listing.hosts.contains { host in
            host.panes.contains { $0.terminal == id || $0.sessionID == id }
        }
    }

    /// Computers ordered by recent Terminal use first, keeping the hub's order for the rest.
    static func orderedComputers(_ computers: [Computer], recents: [HomeTerminalRecents.Entry]) -> [Computer] {
        var rank: [MachineRef: Int] = [:]
        for (index, entry) in recents.enumerated() where rank[entry.machine] == nil {
            rank[entry.machine] = index
        }
        return computers.enumerated().sorted { lhs, rhs in
            let a = rank[lhs.element.ref] ?? Int.max
            let b = rank[rhs.element.ref] ?? Int.max
            if a != b { return a < b }
            return lhs.offset < rhs.offset
        }.map(\.element)
    }

    /// All shell IDs closed by a close action: every pane sharing `target.tabID` when `closeTab` is true, or just `target.id`.
    static func closedShellIDs(for target: Shell, in shells: [Shell], closeTab: Bool) -> [String] {
        guard closeTab, !target.tabID.isEmpty else { return [target.id] }
        let ids = shells.filter { $0.tabID == target.tabID }.map(\.id)
        return ids.isEmpty ? [target.id] : ids
    }

    /// The shell to show after closing `terminal` (or its whole tab when `closeTab` is true) in the My terminals strip;
    /// nil leaves the closed state.
    static func nextShellAfterClosing(_ terminal: String, in shells: [Shell], closeTab: Bool = false) -> Shell? {
        guard let index = shells.firstIndex(where: { $0.id == terminal }) else { return shells.last }
        let closedIDs: Set<String>
        if closeTab, !shells[index].tabID.isEmpty {
            let tabID = shells[index].tabID
            closedIDs = Set(shells.filter { $0.tabID == tabID }.map(\.id))
        } else {
            closedIDs = [terminal]
        }
        if let after = shells[index...].first(where: { !closedIDs.contains($0.id) }) {
            return after
        }
        return shells[..<index].last(where: { !closedIDs.contains($0.id) })
    }

    /// Display label for one My terminals shell tab/chip.
    static func shellDisplayLabel(_ shell: Shell) -> String {
        let trimmed = shell.label.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? String(localized: "Terminal") : trimmed
    }

    /// Short localized reason why a computer cannot keep My terminals in the switcher; nil when ready.
    static func computerReason(_ computer: Computer, listing: ListingState?) -> String? {
        if !computer.supportsHomeSpace {
            return String(localized: "homeTerminal.reason.hubOutdated", defaultValue: "Hub needs an update",
                          comment: "Short switcher reason when the computer's hub does not support Terminal home space")
        }
        if !computer.online {
            return String(localized: "homeTerminal.reason.offline", defaultValue: "Offline",
                          comment: "Short switcher reason when a computer is offline")
        }
        guard let listing else {
            return String(localized: "homeTerminal.reason.reading", defaultValue: "Checking…",
                          comment: "Short switcher reason while reading a computer's terminals")
        }
        switch listing {
        case .loading:
            return String(localized: "homeTerminal.reason.reading", defaultValue: "Checking…",
                          comment: "Short switcher reason while reading a computer's terminals")
        case .failed:
            return String(localized: "homeTerminal.reason.readFailed", defaultValue: "Couldn't check",
                          comment: "Short switcher reason when reading a computer's terminals failed")
        case .loaded(let panes):
            switch availability(features: [feature], online: true, listing: panes) {
            case .ready:
                return nil
            case .unavailable(.nodeOutdated):
                return String(localized: "homeTerminal.reason.outdated", defaultValue: "Needs a Persona update",
                              comment: "Short switcher reason when the computer's node is outdated")
            case .unavailable(.otherEngine):
                return String(localized: "homeTerminal.reason.otherEngine", defaultValue: "Can't keep terminals",
                              comment: "Short switcher reason when the computer's terminal engine cannot keep home space")
            case .unavailable(.noEngine):
                return String(localized: "homeTerminal.reason.noEngine", defaultValue: "Can't open terminals",
                              comment: "Short switcher reason when the computer has no supported terminal engine")
            case .unavailable(.hubOutdated):
                return String(localized: "homeTerminal.reason.hubOutdated", defaultValue: "Hub needs an update",
                              comment: "Short switcher reason when the computer's hub does not support Terminal home space")
            case .unavailable(.offline), .unavailable(.unknownComputer):
                return String(localized: "homeTerminal.reason.offline", defaultValue: "Offline",
                              comment: "Short switcher reason when a computer is offline")
            case .unavailable(.loading):
                return String(localized: "homeTerminal.reason.reading", defaultValue: "Checking…",
                              comment: "Short switcher reason while reading a computer's terminals")
            }
        }
    }

    /// Localized title and detail for an unavailable Terminal home-space state.
    static func unavailableSummary(_ reason: Unavailable, computer: String) -> StatusMessage {
        switch reason {
        case .hubOutdated:
            return StatusMessage(
                title: String(localized: "homeTerminal.hubOutdated.title", defaultValue: "Update the hub to use Terminal",
                              comment: "Title when the connected hub does not support Terminal home space"),
                detail: String(localized: "homeTerminal.hubOutdated.detail", defaultValue: "The hub this device is connected to can't open your terminals yet.",
                               comment: "Detail when the connected hub does not support Terminal home space")
            )
        case .unknownComputer:
            return StatusMessage(
                title: String(localized: "homeTerminal.unknown.title", defaultValue: "This computer isn't listed",
                              comment: "Title when the requested computer is not paired"),
                detail: String(localized: "homeTerminal.unknown.detail", defaultValue: "Pick one of your computers.",
                               comment: "Detail when the requested computer is not paired")
            )
        case .offline:
            return StatusMessage(
                title: String(localized: "homeTerminal.offline.title", defaultValue: "\(computer) is offline",
                              comment: "Title when the chosen computer for Terminal is offline"),
                detail: String(localized: "homeTerminal.offline.detail", defaultValue: "Your terminals there come back once it reconnects. You can also pick another computer.",
                               comment: "Detail when the chosen computer for Terminal is offline")
            )
        case .loading:
            return StatusMessage(
                title: String(localized: "homeTerminal.loading.title", defaultValue: "Opening a shell on \(computer)…",
                              comment: "Title while checking or opening a shell on a computer"),
                detail: String(localized: "homeTerminal.loading.detail", defaultValue: "Checking the terminals on \(computer).",
                               comment: "Detail while checking terminals on a computer")
            )
        case .nodeOutdated:
            return StatusMessage(
                title: String(localized: "homeTerminal.nodeOutdated.title", defaultValue: "Update Persona on \(computer)",
                              comment: "Title when the computer's Persona node is too old for My terminals"),
                detail: String(localized: "homeTerminal.nodeOutdated.detail", defaultValue: "The Persona on this computer is too old to keep your terminals. Update it from its page.",
                               comment: "Detail when the computer's Persona node is too old for My terminals")
            )
        case .otherEngine:
            return StatusMessage(
                title: String(localized: "homeTerminal.otherEngine.title", defaultValue: "\(computer) can't keep your terminals",
                              comment: "Title when the computer only has terminal engines without home space support"),
                detail: String(localized: "homeTerminal.otherEngine.detail", defaultValue: "The terminal apps on it can't keep your terminals. Its page shows what to set up.",
                               comment: "Detail when the computer only has terminal engines without home space support")
            )
        case .noEngine:
            return StatusMessage(
                title: String(localized: "homeTerminal.noEngine.title", defaultValue: "\(computer) can't open terminals",
                              comment: "Title when the computer has no terminal engine Persona can use"),
                detail: String(localized: "homeTerminal.noEngine.detail", defaultValue: "It has no terminal app Persona can use. Its page shows what to set up.",
                               comment: "Detail when the computer has no terminal engine Persona can use")
            )
        }
    }

    /// Resolves which computer and shell Terminal should display, mirroring Web's `resolveHome`:
    /// explicit computer -> most recently used computer (never silently swapped if offline) ->
    /// sole capable online computer -> sole outdated online computer -> picker / empty status.
    static func resolve(
        hubSupported: Bool,
        computers: [Computer],
        requestedMachine: MachineRef? = nil,
        requestedTerminal: String? = nil,
        recents: [HomeTerminalRecents.Entry] = [],
        listings: [MachineRef: ListingState] = [:],
        gone: Set<SessionKey> = []
    ) -> Resolution {
        guard hubSupported else { return .hubOutdated }
        let byRef = Dictionary(computers.map { ($0.ref, $0) }, uniquingKeysWith: { first, _ in first })

        let target: Computer
        if let requestedMachine {
            guard let matched = byRef[requestedMachine] else { return .unknown(requestedMachine) }
            target = matched
        } else if let remembered = recents.lazy.compactMap({ byRef[$0.machine] }).first {
            target = remembered
        } else {
            if computers.isEmpty { return .noComputers }
            let online = computers.filter(\.online)
            if online.isEmpty { return .noneOnline }
            let supportedOnline = online.filter(\.supportsHomeSpace)
            let candidates = supportedOnline.isEmpty ? online : supportedOnline
            if candidates.contains(where: { listing in
                guard let state = listings[listing.ref] else { return true }
                if case .loading = state { return true }
                return false
            }) {
                return .reading
            }
            let capable = candidates.filter { computer in
                guard case .loaded(let panes)? = listings[computer.ref] else { return false }
                let features: Set<String> = computer.supportsHomeSpace ? [feature] : []
                return availability(features: features, online: true, listing: panes) == .ready
            }
            if capable.count > 1 { return .pick(capable.map(\.ref)) }
            if let sole = capable.first {
                target = sole
            } else {
                let outdated = candidates.filter { computer in
                    guard case .loaded(let panes)? = listings[computer.ref] else { return false }
                    let features: Set<String> = computer.supportsHomeSpace ? [feature] : []
                    return availability(features: features, online: true, listing: panes) == .unavailable(.nodeOutdated)
                }
                guard outdated.count == 1, let soleOutdated = outdated.first else { return .noneCapable }
                target = soleOutdated
            }
        }

        if !target.supportsHomeSpace { return .unsupported(target.ref, .hubOutdated) }
        if !target.online { return .offline(target.ref) }
        guard let state = listings[target.ref] else { return .loading(target.ref) }
        let panes: TerminalPanes
        switch state {
        case .loading:
            return .loading(target.ref)
        case .failed(let message):
            return .failed(target.ref, message)
        case .loaded(let loaded):
            panes = loaded
        }

        if case .unavailable(let reason) = availability(features: [feature], online: true, listing: panes) {
            return .unsupported(target.ref, reason)
        }

        func isGone(_ id: String) -> Bool {
            gone.contains(SessionKey(group: target.ref.group, machineID: target.ref.id, sessionID: id))
        }

        if requestedMachine == target.ref, let requestedTerminal, !requestedTerminal.isEmpty {
            if !isGone(requestedTerminal) {
                return .show(target.ref, requestedTerminal)
            }
            if let fallback = space(in: panes)?.shells.filter({ !isGone($0.id) }).last {
                return .show(target.ref, fallback.id)
            }
            return .closed(target.ref)
        }

        if let last = recents.first(where: { $0.machine == target.ref })?.terminal,
           !last.isEmpty, !isGone(last),
           space(in: panes)?.containsTerminal(last) == true {
            return .show(target.ref, last)
        }

        return .create(target.ref)
    }

    private static func paneNumber(_ id: String) -> Int {
        guard let suffix = id.range(of: ":p", options: .backwards) else { return Int.max }
        return Int(id[suffix.upperBound...]) ?? Int.max
    }
}

private nonisolated struct HomeShellRequest: Encodable, Sendable {
    let home = true
    let reuse: Bool
    let cwd: String?
    let kind: String?
}

extension APIClient {
    fileprivate func homeShell(machine: String, reuse: Bool, cwd: String?, kind: String?) async throws -> NewShell {
        let data = try await nodeAction(machine: machine, "panes", HomeShellRequest(reuse: reuse, cwd: cwd, kind: kind))
        return try JSON.decoder.decode(NewShell.self, from: data)
    }
}

extension AppModel {
    func supportsHomeTerminal(group: String) -> Bool {
        guard let owner = link(group), owner.surfaceCapabilitiesConfig == owner.config else { return false }
        return HomeTerminal.isOffered(features: owner.features)
    }

    var supportsHomeTerminal: Bool {
        groupIDs.contains { supportsHomeTerminal(group: $0) }
    }

    func homeTerminalComputers(including requested: MachineRef? = nil) -> [HomeTerminal.Computer] {
        let scope = assistantScope
        let scoped = machineChoices.filter { choice in
            let ref = MachineRef(path: choice.id)
            if requested == ref { return true }
            return scope.has(choice.manager, group: choice.group)
        }
        return scoped.map { choice in
            let ref = MachineRef(path: choice.id)
            return HomeTerminal.Computer(
                ref: ref,
                name: choice.name,
                symbol: choice.symbol,
                online: self.machine(ref)?.online ?? false,
                supportsHomeSpace: supportsHomeTerminal(group: ref.group)
            )
        }
    }

    func homeTerminalAvailability(on machine: MachineRef, listing: TerminalPanes?) -> HomeTerminal.Availability {
        let owner = link(machine.group)
        let features = owner.flatMap { $0.surfaceCapabilitiesConfig == $0.config ? $0.features : nil } ?? []
        return HomeTerminal.availability(features: features, online: self.machine(machine)?.online, listing: listing)
    }

    /// Uses the computer's group even when another hub is selected. The request never names a workspace.
    func openHomeTerminal(on machine: MachineRef, listing: TerminalPanes, reuse: Bool,
                          cwd: String? = nil, kind: String? = nil) async throws -> SessionKey {
        if case .unavailable(let reason) = homeTerminalAvailability(on: machine, listing: listing) { throw reason }
        guard var client = api(machine.group) else { throw HomeTerminal.Unavailable.hubOutdated }
        if let wait = client.requestRoute {
            let advertised = client.config
            client.requestRoute = {
                // A different hub may ignore home and open an ordinary shell in cwd.
                let selected = try await wait() ?? advertised
                guard selected == advertised else { throw HomeTerminal.Unavailable.hubOutdated }
                return selected
            }
        }
        let shell = try await client.homeShell(machine: machine.id, reuse: reuse, cwd: cwd, kind: kind)
        return SessionKey(group: machine.group, machineID: machine.id, sessionID: shell.terminal)
    }
}

/// A device-local list of the computers used most recently and the last terminal shown on each. Disk IO is serialized
/// by the actor. Only the hub group, computer ID and terminal address are persisted.
actor HomeTerminalRecents {
    nonisolated struct Entry: Codable, Equatable, Sendable {
        let machine: MachineRef
        var terminal: String?
    }

    static let shared = HomeTerminalRecents()
    private let folder: URL?
    private var loaded: [Entry]?
    private var directory: URL { folder ?? URL.applicationSupportDirectory.appending(path: "terminal-home") }
    private static let name = "recents"
    private static let limit = 20

    init(folder: URL? = nil) { self.folder = folder }

    func entries() -> [Entry] {
        if let loaded { return loaded }
        let entries = StateCache.load(Self.name, as: [Entry].self, in: directory) ?? []
        loaded = entries
        return entries
    }

    func noteShown(machine: MachineRef, terminal: String) {
        let entry = Entry(machine: machine, terminal: terminal)
        let current = entries()
        guard !terminal.isEmpty, current.first != entry else { return }
        save(Array(([entry] + current.filter { $0.machine != machine }).prefix(Self.limit)))
    }

    /// Keep the computer's place when a refreshed listing confirms that its last terminal closed.
    func forgetTerminal(_ terminal: String, on machine: MachineRef) {
        var current = entries()
        guard let index = current.firstIndex(where: { $0.machine == machine && $0.terminal == terminal }) else { return }
        current[index].terminal = nil
        save(current)
    }

    private func save(_ entries: [Entry]) {
        loaded = entries
        StateCache.saveNow(Self.name, entries, in: directory)
    }
}
