import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The Agents list's node menu (`NodeMenu`, docs/integrations/terminal.md「Node menus」): what it offers and what it sends.
@MainActor struct NodeMenuTests {
    private func session(_ id: String, pane: String? = "w1:p1", state: String = "working", workspace: String? = "w1",
                         space: String = "w1", kind: String? = "herdr", extra: String = "") -> Session {
        let paneField = pane.map { #","pane_id":"\#($0)""# } ?? ""
        let wsField = workspace.map { #","workspace_id":"\#($0)""# } ?? ""
        let kindField = kind.map { #","space_kind":"\#($0)""# } ?? ""
        let json = """
        {"machine_id":"m","session_id":"\(id)","title":"\(id)","cwd":"/tmp/p","status":"idle","state":"\(state)",
         "space_id":"\(space)","space_name":"app","tab_id":"w1:t1"\(paneField)\(wsField)\(kindField)\(extra)}
        """
        do { return try JSON.decoder.decode(Session.self, from: Data(json.utf8)) }
        catch { fatalError("bad fixture: \(error)") }
    }

    private func group(_ sessions: [Session], space: String = "w1") -> SpaceGroup {
        SpaceGroup(id: "m/\(space)", machineID: "m", spaceID: space, name: "app", index: 0, sessions: sessions)
    }

    /// What an older node (no `abilities`) did, by host: the menus fall back to it.
    private func fallback(_ s: Session) -> HostAbilities { .fallback(HostAbilities.host(of: s)) }

    /// A live pane the app may drive gets the items its host does (#17056): herdr all three, Orca Git (an older node),
    /// Tern and botmux none.
    @Test func paneItemsFollowWhatThePanesHostDoes() {
        let all = NodeMenu.PaneItems(split: true, git: true, closeTab: true)
        #expect(NodeMenu.paneItems(session("a"), abilities: fallback(session("a"))) == all)
        let noPane = session("a", pane: nil)
        #expect(!NodeMenu.paneItems(noPane, abilities: .all).any, "no pane: nothing to split")
        let orca = session("a", pane: "orca:x", kind: "orca")
        #expect(NodeMenu.paneItems(orca, abilities: fallback(orca)) == NodeMenu.PaneItems(git: true), "an older node's Orca: Git only")
        let botmux = session("a", pane: "botmux:x", kind: nil)
        #expect(!NodeMenu.paneItems(botmux, abilities: fallback(botmux)).any)
        let tern = session("a", pane: "tern:5", kind: "tern")
        #expect(!NodeMenu.paneItems(tern, abilities: fallback(tern)).any, "Tern renames, but is not asked to split, run git or close")
        #expect(!NodeMenu.paneItems(session("a", state: "offline"), abilities: .all).any)
        #expect(!NodeMenu.paneItems(session("a", extra: #","source_kind":"runtime""#), abilities: .all).any, "a runtime's session has no terminal")
    }

    /// A node that says what Orca does wins over the table: an Orca that splits and closes tabs gets those too, one that
    /// reports no Git loses it.
    @Test func aNodesReportWinsOverTheTable() throws {
        let orca = session("a", pane: "orca:x", kind: "orca")
        let reported = HostAbilities(rename: true, closePane: true, split: true, closeTab: true, git: true)
        #expect(NodeMenu.paneItems(orca, abilities: reported) == NodeMenu.PaneItems(split: true, git: true, closeTab: true))
        #expect(!NodeMenu.paneItems(orca, abilities: HostAbilities(rename: true)).any)
        var noTab = orca
        noTab.tabID = nil
        noTab.slotID = nil
        #expect(!NodeMenu.paneItems(noTab, abilities: reported).closeTab, "no tab to close")
    }

    @Test func spaceItemsFollowWhatTheWorkspacesHostDoes() {
        let herdr = group([session("a")])
        #expect(NodeMenu.spaceItems(herdr, abilities: .all) == NodeMenu.SpaceItems(runHere: true, newWorktree: true, git: true))
        #expect(!NodeMenu.spaceItems(group([session("a", workspace: nil, space: "-")], space: "-"), abilities: .all).any)
        let orca = group([session("a", pane: "orca:x", kind: "orca")])
        #expect(NodeMenu.spaceItems(orca, abilities: .fallback("orca")) == NodeMenu.SpaceItems(newWorktree: true, git: true),
                "an Orca worktree: Git and New Worktree, Run Agent Here once its node says")
        let orcaChat = group([session("a", pane: nil, kind: "orca", extra: #","source_kind":"runtime","source_instance_id":"orca""#)])
        #expect(NodeMenu.spaceItems(orcaChat, abilities: .fallback("orca")).git, "an Orca chat's worktree too")
        let tern = group([session("a", pane: "tern:5", kind: "tern")])
        #expect(!NodeMenu.spaceItems(tern, abilities: .fallback("tern")).any)
        #expect(NodeMenu.kind(tern) == "tern")
        #expect(NodeMenu.workspaceID(group([session("a", workspace: nil)])) == "w1", "falls back to the space id")
    }

    /// A space's host is the engine its agents run in, never the kind of a conversation that joined it (#24961): one folder
    /// is one project (#16965), so a herdr workspace also lists the folder's agy conversations on the Antigravity companion,
    /// which keep `space_kind` "agy" and have no pane. A new tab there opened on the companion (Claude Code refused, agy
    /// out of herdr), and the space's ⋯ offered what the companion can do: nothing.
    @Test func aSpacesHostIsItsEngineNotAJoinedConversationsKind() {
        let companion = session("agy-1", pane: nil, workspace: nil, kind: "agy",
                                extra: #","source_kind":"runtime","source_instance_id":"agy""#)
        let orcaChat = session("a", pane: nil, kind: "orca", extra: #","source_kind":"runtime","source_instance_id":"orca""#)
        let cases: [(name: String, sessions: [Session], kind: String?, host: String?)] = [
            ("herdr with a companion conversation listed first", [companion, session("a")], "herdr", "herdr"),
            ("herdr listed first", [session("a"), companion], "herdr", "herdr"),
            ("companion conversations only", [companion], "agy", "agy"),
            ("an Orca chat", [orcaChat], "orca", "orca"),
            ("Tern", [session("a", pane: "tern:5", kind: "tern")], "tern", "tern"),
            ("botmux: no space kind", [session("a", pane: "botmux:x", kind: nil)], nil, "botmux"),
            ("a companion conversation and a pane with no space kind", [companion, session("a", pane: "botmux:x", kind: nil)],
             "agy", "botmux"),
            ("a plain directory", [session("a", pane: nil, kind: "directory")], "directory", "directory"),
        ]
        for c in cases {
            #expect(NodeMenu.kind(of: c.sessions) == c.kind, "\(c.name)")
            #expect(NodeMenu.host(of: c.sessions) == c.host, "\(c.name)")
            #expect(NodeMenu.kind(group(c.sessions)) == c.kind, "\(c.name)")
            #expect(NodeMenu.host(group(c.sessions)) == c.host, "\(c.name)")
        }
        #expect(NodeMenu.spaceItems(group([companion, session("a")]), abilities: .fallback("herdr"))
                    == NodeMenu.SpaceItems(runHere: true, newWorktree: true, git: true), "the workspace's herdr items")
        // As the menus read them: the host's remembered abilities, else its kind's fallback (none remembered for this computer).
        let unread = SpaceGroup(id: "nodemenu-24961/w1", machineID: "nodemenu-24961", spaceID: "w1", name: "app", index: 0,
                                sessions: [companion, session("a")])
        #expect(NodeMenu.spaceItems(unread) == NodeMenu.SpaceItems(runHere: true, newWorktree: true, git: true))
    }

    /// Both new tabs of a space (its page, a chat's tab list) open in its workspace on the space's host (#24961).
    @Test func aNewTabOpensOnTheSpacesHost() throws {
        let companion = session("agy-1", pane: nil, workspace: nil, kind: "agy",
                                extra: #","source_kind":"runtime","source_instance_id":"agy""#)
        let herdr = session("a")
        let fromCompanion = try #require(SpacePreset.newTab(at: companion, in: [companion, herdr]))
        #expect(fromCompanion.host == "herdr")
        #expect(fromCompanion.workspaceID == "w1" && fromCompanion.machineID == "m" && fromCompanion.cwd == "/tmp/p")
        #expect(SpacePreset.newTab(at: herdr, in: [herdr])?.host == "herdr")
        #expect(SpacePreset.newTab(at: companion, in: [companion])?.host == "agy", "a folder's own space on the companion stays there")
    }

    /// The panes list's `abilities` decode per host, an older node's list without them falls back to the table, and a
    /// read leaves them for the menus.
    @Test func hostAbilitiesDecodeFallBackAndAreRemembered() throws {
        let json = """
        {"hosts":[{"kind":"orca","abilities":{"rename":true,"close_pane":true,"split":true,"close_tab":true,"git":true,"run_here":false},
                   "tabs":[],"panes":[]},
                  {"kind":"tern","tabs":[],"panes":[]},
                  {"kind":"","tabs":[],"panes":[]}]}
        """
        let panes = try JSON.decoder.decode(TerminalPanes.self, from: Data(json.utf8))
        #expect(panes.hosts[0].abilities == HostAbilities(rename: true, closePane: true, split: true, closeTab: true, git: true))
        #expect(panes.hosts[1].reported == nil && panes.hosts[1].abilities == HostAbilities(rename: true))
        #expect(panes.hosts[2].abilities == .all, "a node that does not say runs herdr")
        #expect(HostAbilities.fallback("herdr-core") == HostAbilities(), "nothing for a host the table does not know")

        let memory = HostAbilityMemory()
        let mac = MachineRef(group: "g", id: "nodemenu-mac")
        #expect(memory.abilities(on: mac, host: "orca") == .fallback("orca"), "nothing read yet")
        memory.remember(panes, on: mac)
        #expect(memory.abilities(on: mac, host: "orca").split)
        #expect(memory.abilities(on: mac, host: "") == .all)
        memory.remember(try JSON.decoder.decode(TerminalPanes.self, from: Data(#"{"hosts":[{"kind":"herdr"}]}"#.utf8)), on: mac)
        #expect(memory.abilities(on: mac, host: "orca") == .fallback("orca"), "a host no longer listed falls back")
        #expect(memory.abilities(on: MachineRef(id: "nodemenu-mac"), host: "orca") == .fallback("orca"), "another group's computer")
    }

    /// The host whose abilities a session goes by: the hub's word, its pane's host, an Orca chat's worktree, else herdr.
    @Test func aSessionsHostForItsAbilities() {
        #expect(HostAbilities.host(of: session("a")) == "herdr")
        #expect(HostAbilities.host(of: session("a", pane: "orca:x", kind: "orca")) == "orca")
        #expect(HostAbilities.host(of: session("a", pane: nil, kind: "orca")) == "orca", "an Orca chat has no pane")
        #expect(HostAbilities.host(of: session("a", pane: nil, kind: "directory")) == "herdr")
        #expect(HostAbilities.host(of: session("a", extra: #","host":"herdr-core""#)) == "herdr-core")
    }

    @Test func gitNamesThePaneOrTheWorkspaceAndNothingElse() {
        #expect(NodeMenu.gitBody(.pull, pane: "w1:p1") == ["op": "pull", "pane": "w1:p1"])
        #expect(NodeMenu.gitBody(.push, workspaceID: "w1", kind: "herdr") == ["op": "push", "workspace_id": "w1", "kind": "herdr"])
        #expect(NodeMenu.gitBody(.fetch, workspaceID: "w1", kind: nil) == ["op": "fetch", "workspace_id": "w1"])
        #expect(NodeMenu.GitOp.pull.done("已经是最新") == "拉取：已经是最新")
        #expect(NodeMenu.GitOp.fetch.done(nil) == "获取：完成")
        // what came of it in the app's language (#1888); an older node's own words when there is no outcome
        #expect(NodeMenu.GitOp.push.done(NodeMenu.GitOp.outcome("pushed")) == "推送：已推送")
        #expect(NodeMenu.GitOp.pull.done(NodeMenu.GitOp.outcome("up_to_date")) == "拉取：已经是最新代码")
        #expect(NodeMenu.GitOp.outcome("something_new") == nil)
        #expect(NodeMenu.GitOp.outcome(nil) == nil)
        #expect(NodeMenu.GitOp.allCases.map(\.rawValue) == ["pull", "push", "fetch"])
    }

    @Test func splitAndCloseBodies() {
        #expect(NodeMenu.splitBody(pane: "w1:p1", .right) == ["pane": "w1:p1", "direction": "right"])
        #expect(NodeMenu.splitBody(pane: "w1:p1", .down) == ["pane": "w1:p1", "direction": "down"])
        #expect(NodeMenu.closeTabBody(tabID: "w1:t1", kind: "herdr") == ["tab_id": "w1:t1", "kind": "herdr"])
        #expect(NodeMenu.closeTabBody(tabID: "w1:t1", kind: "") == ["tab_id": "w1:t1"])
    }

    @Test func closeTabAsksFirst() {
        let actions = NodeActions()
        actions.askCloseTab(session("a", extra: #","slot_name":"2""#))
        #expect(actions.closingTab?.tabID == "w1:t1")
        #expect(actions.closingTab?.name == "#2", "a numbered tab reads as in the chat's header")
    }

    /// Push sends the branch off the computer: it waits for a yes, naming where it runs (#1883). Pull and Fetch don't ask.
    @Test func pushAsksFirst() {
        let actions = NodeActions()
        actions.git(.push, session: session("a"))
        #expect(actions.askingPush?.body == ["op": "push", "pane": "w1:p1"])
        #expect(actions.askingPush?.place == "p", "the pane's folder")
        actions.askingPush = nil
        actions.git(.push, space: group([session("a")]))
        #expect(actions.askingPush?.body == ["op": "push", "workspace_id": "w1", "kind": "herdr"])
        #expect(actions.askingPush?.place == "app")
        actions.askingPush = nil
        actions.git(.pull, session: session("a"))
        actions.git(.fetch, space: group([session("a")]))
        #expect(actions.askingPush == nil)
    }

    @Test func shellsAreTheWorkspacesPanesWithoutAnAgent() throws {
        let json = """
        {"hosts":[{"kind":"herdr","stream":true,"new_tab":true,"worktree":true,
          "workspaces":[{"id":"w1","label":"app"}],
          "tabs":[{"id":"w1:t1","workspace_id":"w1","label":"dev"},{"id":"w2:t1","workspace_id":"w2","label":"x"}],
          "panes":[{"pane":"w1:p1","terminal":"pane:w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent":"claude","session_id":"s1"},
                   {"pane":"w1:p2","terminal":"pane:w1:p2","tab_id":"w1:t1","workspace_id":"w1","cwd":"/src/app"},
                   {"pane":"w1:p3","terminal":"pane:w1:p3","tab_id":"w1:t1","workspace_id":"w1","session_id":"s2"},
                   {"pane":"w2:p1","terminal":"pane:w2:p1","tab_id":"w2:t1","workspace_id":"w2"}]},
         {"kind":"orca","workspaces":[],"tabs":[],"panes":[{"pane":"orca:1","tab_id":"t","workspace_id":"w1"}]}]}
        """
        let panes = try JSON.decoder.decode(TerminalPanes.self, from: Data(json.utf8))
        let shells = NodeMenu.shells(in: panes, workspaceID: "w1")
        #expect(shells.map(\.pane) == ["w1:p2"])
        #expect(NodeMenu.shellTitle(shells[0], in: panes) == "dev · app")
        #expect(NodeMenu.herdrHost(panes)?.newTab == true)
        #expect(NodeMenu.herdrHost(panes)?.worktree == true)
    }

    /// Run Agent Here on an Orca space lists Orca's own free shells and opens its new tab there, as web and Android
    /// do (#17056); a space that names no host keeps herdr's.
    @Test func shellsComeFromTheSpacesOwnHost() throws {
        let json = """
        {"hosts":[{"kind":"herdr","new_tab":true,
          "tabs":[{"id":"w1:t1","workspace_id":"w1","label":"dev"}],
          "panes":[{"pane":"w1:p2","terminal":"pane:w1:p2","tab_id":"w1:t1","workspace_id":"w1"}]},
         {"kind":"orca","new_tab":false,
          "tabs":[{"id":"ot1","workspace_id":"w1","label":"main"}],
          "panes":[{"pane":"orca:1","tab_id":"ot1","workspace_id":"w1","cwd":"/src/app"},
                   {"pane":"orca:2","tab_id":"ot1","workspace_id":"w1","agent":"claude","session_id":"s1"},
                   {"pane":"orca:3","tab_id":"ot1","workspace_id":"w2"}]}]}
        """
        let panes = try JSON.decoder.decode(TerminalPanes.self, from: Data(json.utf8))
        let orca = NodeMenu.shells(in: panes, workspaceID: "w1", kind: "orca")
        #expect(orca.map(\.pane) == ["orca:1"])
        #expect(NodeMenu.shellTitle(orca[0], in: panes, kind: "orca") == "main · app")
        #expect(NodeMenu.layoutHost(panes, kind: "orca")?.newTab == false)
        #expect(NodeMenu.shells(in: panes, workspaceID: "w1", kind: "herdr").map(\.pane) == ["w1:p2"])
        #expect(NodeMenu.shells(in: panes, workspaceID: "w1", kind: "").map(\.pane) == ["w1:p2"])
        #expect(NodeMenu.shells(in: panes, workspaceID: "w1", kind: "tern").isEmpty, "a host the layout lacks has none")
    }

    @Test func anOldNodesLayoutDecodes() throws {
        let panes = try JSON.decoder.decode(TerminalPanes.self, from: Data(#"{"hosts":[{"kind":"herdr"}]}"#.utf8))
        #expect(NodeMenu.herdrHost(panes)?.worktree == false)
        #expect(NodeMenu.shells(in: panes, workspaceID: "w1").isEmpty)
    }

    /// Claude Code runs in a shell; Codex only where the computer keeps the shell when its start fails (#5504).
    @Test func claudeAndRunHereCodexLaunchersRunInAShell() {
        #expect(NodeMenu.launchableHere(Launcher(name: "claude")))
        #expect(NodeMenu.launchableHere(Launcher(name: "c2", agent: "claude")))
        #expect(!NodeMenu.launchableHere(Launcher(name: "codex", agent: "codex")))
        #expect(!NodeMenu.launchableHere(Launcher(name: "codex", agent: "codex", promptOptional: true)))
        #expect(!NodeMenu.launchableHere(Launcher(name: "codex", agent: "codex", promptOptional: true, runHere: false)))
        #expect(NodeMenu.launchableHere(Launcher(name: "codex", agent: "codex", promptOptional: true, runHere: true)))
    }

    /// The computer's word decodes, and an older computer's list, without it, does too.
    @Test func runHereDecodes() throws {
        let list = try JSON.decoder.decode([Launcher].self, from: Data(#"[{"name":"codex","agent":"codex","prompt_optional":true,"run_here":true},{"name":"cx"}]"#.utf8))
        #expect(list[0].runHere == true && list[1].runHere == nil)
    }

    /// The footer names Codex, and where it starts, only on a computer with a Codex launcher it doesn't offer here
    /// (#5275, #5504).
    @Test func runHereFooterMentionsCodexOnlyWhereItIsLeftOut() {
        let plain = NodeMenu.runHereFooter([Launcher(name: "claude"), Launcher(name: "c2", agent: "claude")])
        let withCodex = NodeMenu.runHereFooter([Launcher(name: "claude"), Launcher(name: "codex", agent: "codex", promptOptional: true)])
        let offered = NodeMenu.runHereFooter([Launcher(name: "claude"), Launcher(name: "codex", agent: "codex", promptOptional: true, runHere: true)])
        #expect(!plain.contains("Codex"))
        #expect(withCodex.contains("Codex"))
        #expect(withCodex.hasPrefix(plain), "the Codex line comes after the same first sentence")
        #expect(offered == plain, "Codex offered here needs no word on where it starts")
        #expect(NodeMenu.runHereFooter([]) == plain)
    }

    /// Run Agent Here opens the agent it started (#3287): the session `panes/agent` names, on the space's computer and
    /// hub group; an answer that names none leaves the list in front.
    @Test func runHereOpensTheSessionTheAnswerNames() {
        let started = NodeMenu.startedChat(Data(#"{"session_id":"s9"}"#.utf8), on: MachineRef(group: "", id: "m"))
        #expect(started == SessionKey(machineID: "m", sessionID: "s9"))
        let elsewhere = NodeMenu.startedChat(Data(#"{"session_id":" s9 "}"#.utf8), on: MachineRef(group: "work", id: "m"))
        #expect(elsewhere == SessionKey(group: "work", machineID: "m", sessionID: "s9"), "another group's computer keeps its group")
        #expect(NodeMenu.startedChat(Data("{}".utf8), on: MachineRef(group: "", id: "m")) == nil)
        #expect(NodeMenu.startedChat(Data(#"{"session_id":""}"#.utf8), on: MachineRef(group: "", id: "m")) == nil)
        #expect(NodeMenu.startedChat(Data(), on: MachineRef(group: "", id: "m")) == nil, "an empty answer")
    }

    @Test func rowMenuIsNotEqualWhenItsPaneItemsChange() {
        let actions = AgentMenuHandlers()
        let s = session("a", pane: nil)
        let before = AgentActionFacts(session: s)
        let a = AgentActionMenu(facts: before, handlers: actions)
        var paned = s
        paned.paneID = "w1:p1"
        let after = AgentActionFacts(session: paned)
        let b = AgentActionMenu(facts: after, handlers: actions)
        #expect(before != after)
        #expect(a.facts.items.map(\.id) != b.facts.items.map(\.id))
        #expect(a != b)
    }
}
