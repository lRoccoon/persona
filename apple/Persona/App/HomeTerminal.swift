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
