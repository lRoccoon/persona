import Foundation
import Testing
@testable import Persona
import PersonaWire

@MainActor
struct HomeTerminalTests {
    private static let listingJSON = """
    {"hosts":[
      {"kind":"orca","new_tab":true,"workspaces":[{"id":"w9","label":"Project"}],
       "panes":[{"pane":"orca:1","workspace_id":"w9"}]},
      {"kind":"herdr","new_tab":true,"abilities":{"home_space":true},"workspaces":[
        {"id":"w1","label":"~"}, {"id":"w2","label":"Persona ~/","role":"future"},
        {"id":"w9","label":"Persona ~/","role":"home"}],
       "tabs":[
        {"id":"w9:t2","workspace_id":"w9","label":"","number":3},
        {"id":"w9:t9","workspace_id":"w9","label":"shell","number":1}],
       "panes":[
        {"pane":"w1:p1","workspace_id":"w1"},
        {"pane":"w9:p10","workspace_id":"w9","tab_id":"w9:t9","title":"zsh"},
        {"pane":"w9:p3","workspace_id":"w9","tab_id":"w9:t2","title":" tail ","foreground":"tail"},
        {"pane":"w9:p2","workspace_id":"w9","tab_id":"w9:t9","title":"zsh","foreground":"vim"},
        {"pane":"w9:p4","workspace_id":"w9","agent":"claude"},
        {"pane":"w9:p5","workspace_id":"w9","session_id":"agent-id"},
        {"pane":"w9:p6","workspace_id":"w9","agent_session":"stopped-id"}]}
    ]}
    """

    private func listing(_ json: String = Self.listingJSON) throws -> TerminalPanes {
        try JSON.decoder.decode(TerminalPanes.self, from: Data(json.utf8))
    }

    private func hello(_ json: String) throws -> HubHello {
        guard case let .hello(hello) = ServerEvent.decode(Data(json.utf8)) else {
            throw CocoaError(.coderInvalidValue)
        }
        return hello
    }

    @Test func hubAndComputerMustEachAdvertiseSupport() throws {
        let current = try hello(#"{"type":"hello","features":["terminal_panes","pane_home_space"]}"#)
        let older = try hello(#"{"type":"hello","features":["terminal_panes"]}"#)
        let legacy = try hello(#"{"type":"hello"}"#)
        let supported = try listing(#"{"hosts":[{"kind":"herdr","new_tab":true,"abilities":{"home_space":true}}]}"#)
        let oldNode = try listing(#"{"hosts":[{"new_tab":true}]}"#)
        let otherEngine = try listing(#"{"hosts":[{"kind":"herdr-core","new_tab":true,"abilities":{"home_space":false}}]}"#)
        let noEngine = try listing(#"{"hosts":[{"kind":"herdr","new_tab":false,"abilities":{"rename":true}}]}"#)

        func availability(_ hub: HubHello, _ panes: TerminalPanes?, online: Bool? = true) -> HomeTerminal.Availability {
            HomeTerminal.availability(features: Set(hub.features), online: online, listing: panes)
        }

        #expect(availability(current, supported) == .ready, "a home workspace is made on first use")
        #expect(availability(older, supported) == .unavailable(.hubOutdated))
        #expect(availability(legacy, supported, online: false) == .unavailable(.hubOutdated))
        #expect(availability(current, supported, online: false) == .unavailable(.offline))
        #expect(availability(current, supported, online: nil) == .unavailable(.unknownComputer))
        #expect(availability(current, nil) == .unavailable(.loading))
        #expect(availability(current, oldNode) == .unavailable(.nodeOutdated))
        #expect(availability(current, otherEngine) == .unavailable(.otherEngine))
        #expect(availability(current, noEngine) == .unavailable(.noEngine))
        #expect(oldNode.hosts.first?.reported == nil)
        #expect(oldNode.hosts.first?.abilities.rename == true)
        #expect(oldNode.hosts.first?.abilities.homeSpace == false)
        #expect(noEngine.hosts.first?.reported?.homeSpace == false)
    }

    @Test func homeRoleNamesAndGroupsShellsOnTheOwningHost() throws {
        let list = try listing()
        let host = try #require(list.hosts.last)
        #expect(host.reported?.homeSpace == true)
        #expect(host.workspaces.map(\.role) == [.ordinary, .unknown, .home])
        #expect(host.ordinaryWorkspaces.map(\.displayName) == ["~", "Persona ~/"])

        let home = try #require(HomeTerminal.space(in: list))
        #expect(home.workspace.id == "w9")
        #expect(home.host.kind == "herdr")
        #expect(home.workspace.displayName == String(localized: "My terminals"))
        #expect(home.workspace.displayName != home.workspace.label)
        let shells = home.shells
        #expect(shells.map(\.id) == ["pane:w9:p2", "pane:w9:p10", "pane:w9:p3"])
        #expect(shells.map(\.number) == [1, 1, 3])
        #expect(shells.map(\.label) == ["shell", "shell", "tail"])
        #expect(shells.map(\.title) == ["zsh · vim", "zsh", "tail"])
        #expect(home.containsTerminal("pane:w9:p2"))
        #expect(home.containsTerminal("agent-id"), "a remembered Agent terminal can still belong to the space")
        #expect(!home.containsTerminal("pane:w1:p1"))
        #expect(!home.containsTerminal("pane:orca:1"))

        let old = try listing(#"{"hosts":[{"workspaces":[{"id":"w1","label":"~"},{"id":"w2","label":"Persona ~/"}]}]}"#)
        #expect(HomeTerminal.space(in: old) == nil)
        #expect(old.hosts.first?.ordinaryWorkspaces.map(\.displayName) == ["~", "Persona ~/"])
    }

    #if DEBUG
    @Test func homeRequestsFollowTheComputersHubAndEncodeBothReuseValues() async throws {
        let primary = FakeHub(url: "https://primary.invalid")
        let secondary = FakeHub(url: "https://secondary.invalid")
        let path = "/api/v1/machines/computer/panes"
        secondary.on("POST", path, json: #"{"pane":"w9:p2","terminal":"pane:w9:p2","tab_id":"w9:t9"}"#)

        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let group = "terminal-secondary-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: group))
        defer { defaults.removePersistentDomain(forName: group) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) }, hubSelectionDefaults: defaults)
        model.registry = HubRegistry(hubs: [
            PairedHub(config: primary.client.config), PairedHub(config: secondary.client.config, group: group)
        ])
        model.buildLinks()
        let primaryLink = try #require(model.link(""))
        let secondaryLink = try #require(model.link(group))
        primaryLink.transportForTests = primary.client.transport
        secondaryLink.transportForTests = secondary.client.transport
        let computer = try JSON.decoder.decode(Machine.self,
                                               from: Data(#"{"id":"computer","name":"Computer","kind":"link","online":true}"#.utf8))
        model.replaceMachines("", [computer])
        model.replaceMachines(group, [computer])
        secondaryLink.received(try hello(#"{"type":"hello","features":["pane_home_space"]}"#))

        let available = try listing()
        let selected = MachineRef(group: group, id: computer.id)
        let first = try await model.openHomeTerminal(on: selected, listing: available, reuse: true)
        #expect(first == SessionKey(group: group, machineID: computer.id, sessionID: "pane:w9:p2"))
        _ = try await model.openHomeTerminal(on: selected, listing: available, reuse: false, cwd: "/example/project", kind: "herdr")

        await #expect(throws: HomeTerminal.Unavailable.hubOutdated) {
            try await model.openHomeTerminal(on: computer.ref, listing: available, reuse: false, cwd: "/example/project")
        }
        let legacyNode = try listing(#"{"hosts":[{"kind":"herdr","new_tab":true}]}"#)
        await #expect(throws: HomeTerminal.Unavailable.nodeOutdated) {
            try await model.openHomeTerminal(on: selected, listing: legacyNode, reuse: false, cwd: "/example/project")
        }
        #expect(primary.sent("POST", path).isEmpty)
        let bodies = try secondary.sent("POST", path).map {
            try JSON.decoder.decode([String: JSONValue].self, from: #require($0.body))
        }
        #expect(bodies == [
            ["home": .bool(true), "reuse": .bool(true)],
            ["home": .bool(true), "reuse": .bool(false), "cwd": .string("/example/project"), "kind": .string("herdr")]
        ])
    }
    #endif

    @Test func lastTerminalsSurviveReloadAndKeepHubIdentity() async {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let primary = MachineRef(id: "computer")
        let secondary = MachineRef(group: "secondary", id: "computer")
        let store = HomeTerminalRecents(folder: folder)
        #expect(await store.entries().isEmpty)
        await store.noteShown(machine: primary, terminal: "pane:w1:p1")
        await store.noteShown(machine: secondary, terminal: "pane:w9:p2")
        await store.noteShown(machine: primary, terminal: "pane:w1:p3")

        let restored = HomeTerminalRecents(folder: folder)
        let entries = await restored.entries()
        #expect(entries.map(\.machine) == [primary, secondary])
        #expect(entries.map(\.terminal) == ["pane:w1:p3", "pane:w9:p2"])

        await restored.forgetTerminal("pane:w1:p1", on: primary)
        #expect(await restored.entries() == entries)
        await restored.forgetTerminal("pane:w1:p3", on: primary)
        let afterClose = await HomeTerminalRecents(folder: folder).entries()
        #expect(afterClose.map(\.machine) == [primary, secondary])
        #expect(afterClose.map(\.terminal) == [nil, "pane:w9:p2"])
    }

    @Test func terminalEntryGatingAndSidebarRouting() throws {
        #expect(HomeTerminal.isOffered(features: ["terminal_panes", "pane_home_space"]))
        #expect(!HomeTerminal.isOffered(features: ["terminal_panes"]))
        #expect(ShellPage.terminal.isSidebarPlace)
        #expect(SidebarPageRoot.of(.terminal) == .page(ShellRoute.terminal))
        #expect(SidebarPageRoot.page(ShellRoute.terminal).place == .terminal)

        #if DEBUG
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let group = "terminal-gate-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: group))
        defer { defaults.removePersistentDomain(forName: group) }
        let primary = FakeHub(url: "https://primary.invalid")
        let secondary = FakeHub(url: "https://secondary.invalid")
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) }, hubSelectionDefaults: defaults)
        model.registry = HubRegistry(hubs: [
            PairedHub(config: primary.client.config),
            PairedHub(config: secondary.client.config, group: group),
        ])
        model.buildLinks()
        #expect(!model.supportsHomeTerminal)
        let secondaryLink = try #require(model.link(group))
        secondaryLink.received(try hello(#"{"type":"hello","features":["pane_home_space"]}"#))
        #expect(!model.supportsHomeTerminal(group: ""))
        #expect(model.supportsHomeTerminal(group: group))
        #expect(model.supportsHomeTerminal)
        #endif
    }

    @Test func resolveReopensLastShellPreservesOfflineChoiceAndNeverAutoCreatesAfterClose() throws {
        let macA = MachineRef(id: "mac-a")
        let macB = MachineRef(id: "mac-b")
        let compA = HomeTerminal.Computer(ref: macA, name: "Studio", symbol: Theme.Icon.machines, online: true, supportsHomeSpace: true)
        let compB = HomeTerminal.Computer(ref: macB, name: "Laptop", symbol: Theme.Icon.machines, online: true, supportsHomeSpace: true)
        let compAOffline = HomeTerminal.Computer(ref: macA, name: "Studio", symbol: Theme.Icon.machines, online: false, supportsHomeSpace: true)
        let ready = try listing()
        let oldNode = try listing(#"{"hosts":[{"kind":"herdr","new_tab":true}]}"#)

        // Hub without pane_home_space never offers a computer.
        #expect(HomeTerminal.resolve(hubSupported: false, computers: [compA]) == .hubOutdated)
        #expect(HomeTerminal.resolve(hubSupported: true, computers: []) == .noComputers)
        #expect(HomeTerminal.resolve(hubSupported: true, computers: [compAOffline]) == .noneOnline)
        #expect(HomeTerminal.resolve(hubSupported: true, computers: [compA], listings: [:]) == .reading)

        // Multiple capable computers with no recent choice prompt to pick.
        let pick = HomeTerminal.resolve(
            hubSupported: true,
            computers: [compA, compB],
            listings: [macA: .loaded(ready), macB: .loaded(ready)]
        )
        #expect(pick == .pick([macA, macB]))

        // Reopen-by-default: remembered shell still listed in My terminals opens directly.
        let recents = [HomeTerminalRecents.Entry(machine: macA, terminal: "pane:w9:p2")]
        let reopened = HomeTerminal.resolve(
            hubSupported: true,
            computers: [compA, compB],
            recents: recents,
            listings: [macA: .loaded(ready), macB: .loaded(ready)]
        )
        #expect(reopened == .show(macA, "pane:w9:p2"))

        // If the remembered computer is offline, report offline rather than silently switching to macB.
        let offline = HomeTerminal.resolve(
            hubSupported: true,
            computers: [compAOffline, compB],
            recents: recents,
            listings: [macB: .loaded(ready)]
        )
        #expect(offline == .offline(macA))

        // If the remembered shell closed on the computer, ask hub to reuse/create on that computer.
        let missingShellRecents = [HomeTerminalRecents.Entry(machine: macA, terminal: "pane:w9:p999")]
        let recreate = HomeTerminal.resolve(
            hubSupported: true,
            computers: [compA],
            recents: missingShellRecents,
            listings: [macA: .loaded(ready)]
        )
        #expect(recreate == .create(macA))

        // Closing the active shell falls back to a remaining shell; closing the last one lands on `.closed`.
        let oneShell = try listing(#"{"hosts":[{"kind":"herdr","new_tab":true,"abilities":{"home_space":true},"workspaces":[{"id":"w9","label":"Persona ~/","role":"home"}],"tabs":[{"id":"w9:t1","workspace_id":"w9","label":"shell","number":1}],"panes":[{"pane":"w9:p1","workspace_id":"w9","tab_id":"w9:t1"}]}]}"#)
        let closedKey = SessionKey(group: "", machineID: "mac-a", sessionID: "pane:w9:p1")
        let afterLastClosed = HomeTerminal.resolve(
            hubSupported: true,
            computers: [compA],
            requestedMachine: macA,
            requestedTerminal: "pane:w9:p1",
            listings: [macA: .loaded(oneShell)],
            gone: [closedKey]
        )
        #expect(afterLastClosed == .closed(macA))

        // Single outdated online computer is surfaced directly so the user sees how to update it.
        let outdated = HomeTerminal.resolve(
            hubSupported: true,
            computers: [compA],
            listings: [macA: .loaded(oldNode)]
        )
        #expect(outdated == .unsupported(macA, .nodeOutdated))

        // Computer ordering keeps recently used first and remaining in original order.
        let ordered = HomeTerminal.orderedComputers([compA, compB], recents: [HomeTerminalRecents.Entry(machine: macB, terminal: nil)])
        #expect(ordered.map(\.ref) == [macB, macA])
    }

    @Test func myTerminalsPresentationKeepsOrdinaryTildeWorkspaceIntact() throws {
        let list = try listing()
        let sections = TerminalsList.sections(list)
        #expect(sections.canOpenHome)
        #expect(sections.homeTitle == String(localized: "My terminals"))
        #expect(sections.homeShells.map(\.id) == ["pane:w9:p2", "pane:w9:p10", "pane:w9:p3"])
        #expect(sections.homeNonPlainRows.map(\.pane.pane) == ["w9:p4", "w9:p5", "w9:p6"])
        #expect(sections.otherRows.map(\.pane.pane) == ["orca:1", "w1:p1"])

        let spaces = TerminalsList.spaces(list, newSpace: true)
        let ordinaryTilde = try #require(spaces.first { $0.id == "w1" })
        let homeSpace = try #require(spaces.first { $0.id == "w9" && $0.kind == "herdr" })
        #expect(ordinaryTilde.label == "~" && !ordinaryTilde.isHome)
        #expect(homeSpace.label == String(localized: "My terminals") && homeSpace.isHome)

        // Closing a shell in the My terminals strip picks the neighbor or nil when last.
        #expect(HomeTerminal.nextShellAfterClosing("pane:w9:p2", in: sections.homeShells)?.id == "pane:w9:p10")
        #expect(HomeTerminal.nextShellAfterClosing("pane:w9:p3", in: sections.homeShells)?.id == "pane:w9:p10")
        #expect(HomeTerminal.nextShellAfterClosing("pane:w9:p2", in: Array(sections.homeShells.prefix(1))) == nil)

        // Closing a split tab (`closeTab: true`) bookkeeps every pane sharing `tabID` and skips sibling panes when picking next.
        let p2 = try #require(sections.homeShells.first { $0.id == "pane:w9:p2" })
        #expect(HomeTerminal.closedShellIDs(for: p2, in: sections.homeShells, closeTab: true) == ["pane:w9:p2", "pane:w9:p10"])
        #expect(HomeTerminal.closedShellIDs(for: p2, in: sections.homeShells, closeTab: false) == ["pane:w9:p2"])
        #expect(HomeTerminal.nextShellAfterClosing("pane:w9:p2", in: sections.homeShells, closeTab: true)?.id == "pane:w9:p3")
        #expect(HomeTerminal.nextShellAfterClosing("pane:w9:p10", in: sections.homeShells, closeTab: true)?.id == "pane:w9:p3")
        let onlySplitTab = Array(sections.homeShells.prefix(2)) // both pane:w9:p2 and pane:w9:p10 on tab w9:t9
        #expect(HomeTerminal.nextShellAfterClosing("pane:w9:p2", in: onlySplitTab, closeTab: true) == nil)

        // Blank shell label falls back to localized Terminal.
        let unnamed = HomeTerminal.Shell(id: "pane:w9:p1", tabID: "w9:t1", number: 1, label: "  ", title: "")
        #expect(HomeTerminal.shellDisplayLabel(unnamed) == String(localized: "Terminal"))

        // Switcher reasons and unavailable messages are localized and non-empty.
        let offlineComp = HomeTerminal.Computer(ref: MachineRef(id: "m"), name: "Studio", symbol: Theme.Icon.machines, online: false, supportsHomeSpace: true)
        #expect(HomeTerminal.computerReason(offlineComp, listing: nil) != nil)
        let readyComp = HomeTerminal.Computer(ref: MachineRef(id: "m"), name: "Studio", symbol: Theme.Icon.machines, online: true, supportsHomeSpace: true)
        #expect(HomeTerminal.computerReason(readyComp, listing: .loaded(list)) == nil)
        let outdatedSummary = HomeTerminal.unavailableSummary(.nodeOutdated, computer: "Studio")
        #expect(outdatedSummary.title.contains("Studio") && !outdatedSummary.detail.isEmpty)

        // Sessions in home space display localized My terminals while ordinary "~" sessions stay "~".
        let homeAgent = try JSON.decoder.decode(
            Session.self,
            from: Data(#"{"machine_id":"m","session_id":"s1","title":"Agent","cwd":"/home/me","status":"idle","state":"idle","space_id":"w9","space_name":"Persona ~/","space_role":"home"}"#.utf8)
        )
        let tildeAgent = try JSON.decoder.decode(
            Session.self,
            from: Data(#"{"machine_id":"m","session_id":"s2","title":"Work","cwd":"/home/me","status":"idle","state":"idle","space_id":"w1","space_name":"~"}"#.utf8)
        )
        #expect(homeAgent.isHomeSpace)
        #expect(homeAgent.displaySpaceName == String(localized: "My terminals"))
        #expect(!tildeAgent.isHomeSpace)
        #expect(tildeAgent.displaySpaceName == "~")
        let groups = SpaceGroup.build([homeAgent, tildeAgent])
        let homeGroup = try #require(groups.first { $0.spaceID == "w9" })
        let tildeGroup = try #require(groups.first { $0.spaceID == "w1" })
        #expect(homeGroup.isHomeSpace && homeGroup.name == String(localized: "My terminals"))
        #expect(!tildeGroup.isHomeSpace && tildeGroup.name == "~")
    }
}
