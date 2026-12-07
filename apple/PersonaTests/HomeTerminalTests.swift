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
}
