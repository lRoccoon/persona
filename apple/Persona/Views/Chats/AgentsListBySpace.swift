import BeautifulUI
import PersonaModuleAPI
import SwiftUI
import PersonaWire

extension AgentsList {
    // MARK: By space

    /// By Project: the spaces as they always were; with agents on more than one machine, each machine's spaces under its
    /// heading, its quiet ones in its own Idle Spaces (#2108).
    @ViewBuilder func spaceSections(active: [SpaceGroup], quiet: [SpaceGroup], byHost: Bool) -> some View {
        if byHost {
            let hosts = RepoTree.hostOrder(Set((active + quiet).map(\.machineRef)), machines: machines.map(\.ref))
            ForEach(hosts, id: \.self) { ref in
                let mine = active.filter { $0.machineRef == ref }
                let still = quiet.filter { $0.machineRef == ref }
                hostGroup(ref, sessions: (mine + still).flatMap(\.sessions)) {
                    ForEach(mine) { g in spaceSection(g, namesMachine: false) }
                    quietSection(still, title: String(localized: "Idle Spaces"), namesMachine: false)
                }
            }
        } else {
            ForEach(active) { g in spaceSection(g, namesMachine: machineFilter.isEmpty) }
            quietSection(quiet, title: String(localized: "Idle Spaces"), namesMachine: machineFilter.isEmpty)
        }
    }

    /// A space: tap its header to fold it (the counts stay on it); busy (and pinned / looping) agents first, idle ones
    /// fold into one row so a big workspace stays compact. Under a quick filter every agent it left shows.
    func spaceSection(_ g: SpaceGroup, namesMachine: Bool) -> some View {
        foldableSection(g.id) { spaceHeader(g, folded: $0, namesMachine: namesMachine) } content: { agentRows(g.sessions, key: g.id) }
    }

    /// A section that folds from its header. Folded: the header alone, as a plain row. As an empty section each kept a
    /// header's and a section's padding (Collapse All showed six a screen).
    @ViewBuilder func foldableSection<Header: View, Content: View>(_ id: String, @ViewBuilder header: (Bool) -> Header,
                                                                           @ViewBuilder content: () -> Content) -> some View {
        if isFolded(id) {
            Section {
                header(true)
                    // Where a header sits; the floating list: the page's edge, where an open space's title is too.
                    .listRowInsets(floating ? EdgeInsets(top: 0, leading: Theme.Space.page, bottom: 0, trailing: Theme.Space.page)
                                   : Self.foldedHeaderInsets)
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            }
            .listSectionSpacing(.custom(0))
        } else {
            listSection(content: content) { header(false) }
        }
    }

    /// The agents of a space or a working tree: busy (and pinned / looping) ones first, idle ones behind one "N more idle"
    /// row (`key` remembers it open). `depth`: levels in, under a working tree's row (2 under a nested one's).
    /// The agents of a tab with several together, under the tab's row (`tabRows`, #2320).
    @ViewBuilder func agentRows(_ list: [Session], key: String, depth: Int = 0) -> some View {
        let rows = lookup.projection?.rows[key].map { (busy: $0.busy, idle: $0.idle) } ?? order.tabEntries(list, all: quick == .all)
        cappedRows(rows.busy, key: key, depth: depth) { e in entryRows(e, depth: depth) }
        if !rows.idle.isEmpty {
            let idle = rows.idle.flatMap(\.sessions)
            if expandedIdle.contains(key) || !query.isEmpty {
                ForEach(rows.idle) { e in entryRows(e, depth: depth) }
                if query.isEmpty { collapseRow(String(localized: "Hide \(idle.count) Idle"), key: key, depth: depth) }
            } else {
                expandRow(idle, key: key, depth: depth)
            }
        }
    }

    /// One agent's row, or a tab's: its row, then (unless folded) its agents, the starter on top marked, the others a
    /// level in under it.
    @ViewBuilder func entryRows(_ e: TabPanes.Entry, depth: Int = 0) -> some View {
        switch e {
        case .agent(let s):
            slotRow(s, depth: depth)
        case .tab(let g):
            tabRow(g, depth: depth)
            if !isFolded(g.foldID) {
                ForEach(g.sessions) { s in slotRow(s, depth: depth, pane: g.role(of: s), branch: g.isBranch(s)) }
            }
        }
    }

    /// A tab's row: its name, what its most urgent agent is doing in that one's state, 「N 个 Agent」; tap to fold it.
    func tabRow(_ g: TabPanes.Group, depth: Int) -> some View {
        let folded = isFolded(g.foldID)
        // By Repository moves it in by the tree's levels (`TreeIndent`), on the edges of its display's rows.
        let edges = compact ? rowInsets(level: depth) : floating ? Self.tabCapsuleInsets(level: repoTree ? 0 : depth) : nil
        return agentsFoldTrigger(id: g.foldID) {
            TabGroupRow(group: g, folded: folded, preferHerdrTabName: model.prefersHerdrTabName(for: g.lead)).padding(.leading, nested(depth))
                .modifier(TreeIndent(level: repoTree ? depth : 0))
                .modifier(ButtonRowLabel(edges: edges))
        }
        .modifier(FoldAnchor(id: g.foldID, reader: feed.reader))
        .modifier(ButtonRowInsets(edges: edges))
        .listRowBackground(rowBackground(tree: repoTree, floating: floating))
        .listRowSeparator(floating || repoTree ? .hidden : .automatic)
        .accessibilityIdentifier("agents.tab")
    }

    func spaceScope(_ group: SpaceGroup) -> RuntimeSessionLists.Scope {
        var query = listQuery
        query.machine = group.machineID
        query.group = group.workspaceGroupID ?? (group.spaceID == "-" ? "" : group.spaceID)
        return RuntimeSessionLists.Scope(hub: group.group, query: query)
    }

    func machineScope(_ machine: Machine) -> RuntimeSessionLists.Scope {
        var query = listQuery
        query.machine = machine.id
        return RuntimeSessionLists.Scope(hub: machine.group, query: query)
    }

    func repoScope(_ repo: RepoTree.Repo) -> RuntimeSessionLists.Scope {
        var query = listQuery
        query.machine = repo.machine.id
        query.project = repo.path
        return RuntimeSessionLists.Scope(hub: repo.machine.group, query: query)
    }

    /// A visible ⋯ for open / mark read / pin / mute: long press on a list section header does not reach a context menu.
    func spaceHeader(_ g: SpaceGroup, folded isFolded: Bool, namesMachine: Bool) -> some View {
        HStack(spacing: Theme.Space.xs) {
            agentsFoldTrigger(id: g.id) {
                SpaceHeader(group: g, machine: machine(g.machineRef), showMachine: namesMachine,
                            pinned: model.isPinned(g), muted: model.isMuted(g), folded: isFolded)
                    // As tall as the ⋯ beside it: the whole header folds it, not only its words (#3753).
                    .modifier(TouchHeight())
            }
            // Where the header is a row (folded, the floating styles) a long press reaches it: the ⋯'s menu (#19119).
            .contextMenu { spaceLongPressMenu(g) }
            .accessibilityIdentifier("agents.space")
            TodoSpaceTag(group: g) { todoID in openFromList(TodoDetailRoute(id: todoID)) }
            agentsSpaceHeaderActions(g)
        }
        .task(id: spaceScope(g)) { await model.sessionLists.loadCounts(spaceScope(g)) }
    }

    /// A space's ⋯ (`SpaceHeaderMenu`); By Project's workspace groups have none.
    @ViewBuilder func spaceMenu(_ g: SpaceGroup) -> some View {
        if g.workspaceGroupID == nil {
            SpaceHeaderMenu(group: g, isMuted: model.isMuted, rename: { renamingSpace = g }, open: { openFromList(SpaceRoute(id: g.id)) },
                            linkTodo: { linkingSpace = g }).equatable()
        }
    }

    func availableProjectFolder(_ group: SpaceGroup) -> AgentProjectFolder? {
        guard machine(group.machineRef)?.online == true,
              model.sessionLists.hasCompleteSessions(group.group) else { return nil }
        return group.projectFolder
    }

    /// The ⋯ on a space's or a repository's header.
    var headerMenuLabel: some View {
        ThemedIcon(compact ? Theme.Icon.more : Theme.Icon.moreMenu)
            .font(compact ? CompactList.metaStrong : Theme.Font.body)
            .foregroundStyle(.secondary)
            .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
            .contentShape(.rect)
    }

    /// The quiet spaces or repositories, one line each, opened in place: Idle Spaces / Idle Repositories.
    @ViewBuilder func quietSection(_ groups: [SpaceGroup], title: String, namesMachine: Bool, repos: Bool = false) -> some View {
        if !groups.isEmpty {
            listSection {
                ForEach(groups) { g in
                    if repos {
                        QuietRepositorySelection(group: g.id, membership: lookup.projection?.quietRepositoryBySession ?? [:],
                                                 expandedQuiet: expandedQuiet, forceExpanded: !query.isEmpty,
                                                 enabled: repoTree && !ownsTop && openedWorkspace == nil) { selected in
                            quietRow(g, namesMachine: namesMachine, repo: true, selected: selected)
                        }
                    } else {
                        quietRow(g, namesMachine: namesMachine, repo: false, selected: false)
                    }
                }
            } header: {
                SectionHeader(title: title, count: groups.count, tone: StatusPalette.idle)
            }
        }
    }

    /// An Idle Spaces row's long press, on its own row (not its opened agents'); Idle Repositories' rows have none.
    @ViewBuilder func quietMenu(_ g: SpaceGroup, repo: Bool) -> some View {
        if !repo { spaceLongPressMenu(g) }
    }

    @ViewBuilder func quietRow(_ g: SpaceGroup, namesMachine: Bool, repo: Bool, selected: Bool) -> some View {
        if compact {
            compactQuietSpace(g, namesMachine: namesMachine, repo: repo, selected: selected)
        } else if capsules {
            quietSpaceCard(g, namesMachine: namesMachine, repo: repo, selected: selected)
        } else if floatingCards {
            quietSpaceStateCard(g, namesMachine: namesMachine, repo: repo, selected: selected)
        } else {
            let open = expandedQuiet.contains(g.id) || !query.isEmpty
            let row = DisclosureSection(isExpanded: Binding(
                get: { open },
                set: { if $0 { expandedQuiet.insert(g.id) } else { expandedQuiet.remove(g.id) } }
            )) {
                let roles = TabPanes.roles(g.sessions)
                ForEach(TabPanes.grouped(ordered(g.sessions))) { s in slotRow(s, pane: roles[s.key]) }
            } label: {
                QuietSpaceRow(group: g, machine: machine(g.machineRef), showMachine: namesMachine, repo: repo)
                    .contextMenu { quietMenu(g, repo: repo) }
            }
            .accessibilityAddTraits(selected ? .isSelected : [])
            if open {
                // A DisclosureSection gives its identifier to every built child; leave the agent rows' own ids intact.
                row
            } else if selected {
                row.accessibilityIdentifier("agents.quietSpace")
                    .listRowBackground(treeBackground(true))
            } else {
                row.accessibilityIdentifier("agents.quietSpace")
            }
        }
    }


    /// Compact List: a quiet space as one row like an agent's, its agents under it when opened (a DisclosureGroup's own row
    /// is taller and its arrow heavier than everything else in the list).
    @ViewBuilder func compactQuietSpace(_ g: SpaceGroup, namesMachine: Bool, repo: Bool, selected: Bool) -> some View {
        let open = expandedQuiet.contains(g.id) || !query.isEmpty
        agentsQuietToggle(id: g.id, open: open) {
            CompactQuietSpaceRow(group: g, machine: machine(g.machineRef), showMachine: namesMachine, expanded: open, repo: repo)
                .modifier(ButtonRowLabel(edges: CompactList.rowInsets))
        }
        .contextMenu { quietMenu(g, repo: repo) }
        .modifier(ButtonRowInsets(edges: CompactList.rowInsets))
        .listRowBackground(selected ? treeBackground(true) : nil)
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier("agents.quietSpace")
        if open {
            let roles = TabPanes.roles(g.sessions)
            ForEach(TabPanes.grouped(ordered(g.sessions))) { s in slotRow(s, pane: roles[s.key]) }
        }
    }


    /// The capsules: a quiet space is one card, its title on top and, opened, its agents under it, set in a level.
    @ViewBuilder func quietSpaceCard(_ g: SpaceGroup, namesMachine: Bool, repo: Bool, selected: Bool) -> some View {
        let open = expandedQuiet.contains(g.id) || !query.isEmpty
        agentsQuietToggle(id: g.id, open: open) {
            QuietSpaceCardHead(group: g, machine: machine(g.machineRef), showMachine: namesMachine, open: open, repo: repo, selected: selected)
        }
        .contextMenu { quietMenu(g, repo: repo) }
        .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.page, bottom: open ? 0 : Theme.Space.xs, trailing: Theme.Space.page))
        .listRowBackground(Color.clear)
        .listRowSeparator(.hidden)
        .accessibilityIdentifier("agents.quietSpace")
        if open {
            // A card is one surface: a tab's agents sit together in it, named and marked, without a row of the tab's own.
            let rows = TabPanes.grouped(ordered(g.sessions)), roles = TabPanes.roles(g.sessions)
            ForEach(rows) { s in slotRow(s, cardLast: s.id == rows.last?.id, pane: roles[s.key]) }
        }
    }

    /// State Cards (#2530): a quiet space is a card of its own as its agents are, its title and the chevron that turns as
    /// it opens; opened, its agents' cards under it, a level in.
    @ViewBuilder func quietSpaceStateCard(_ g: SpaceGroup, namesMachine: Bool, repo: Bool, selected: Bool) -> some View {
        let open = expandedQuiet.contains(g.id) || !query.isEmpty
        agentsQuietToggle(id: g.id, open: open) {
            HStack(spacing: Theme.Space.s) {
                QuietSpaceRow(group: g, machine: machine(g.machineRef), showMachine: namesMachine, repo: repo)
                FoldChevron(folded: !open)
            }
            .card(padding: Theme.Space.m)
            .contentShape(.rect)
        }
        .contextMenu { quietMenu(g, repo: repo) }
        .listRowInsets(Self.capsuleInsets)
        .listRowBackground(Color.clear)
        .listRowSeparator(.hidden)
        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier("agents.quietSpace")
        if open {
            let roles = TabPanes.roles(g.sessions)
            ForEach(TabPanes.grouped(ordered(g.sessions))) { s in slotRow(s, depth: 1, pane: roles[s.key]) }
        }
    }
}
