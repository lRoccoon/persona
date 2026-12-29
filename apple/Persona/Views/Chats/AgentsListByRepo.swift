import BeautifulUI
import PersonaModuleAPI
import SwiftUI
import PersonaWire

extension AgentsList {
    // MARK: By repository

    /// The fold id of a machine where the list is split by machine: the same in By Repository, By Project and By Machine.
    static func hostFoldID(_ ref: MachineRef) -> String { "machine/" + ref.path }

    /// Nothing going on in it: every agent idle (none pinned, looping or with work in the background). Under a quick
    /// filter nothing is quiet: every repository it leaves is listed.
    func isQuiet(_ r: RepoTree.Repo) -> Bool {
        !r.structured && (lookup.projection?.repositories[r.id]?.quiet ?? (quick == .all && r.sessions.allSatisfy { !stays($0) }))
    }

    /// By Repository (#2108): the machines when there is more than one, each machine's repositories by name with their working
    /// trees in their card, as Orca's projects; repositories with nothing going on fold into the machine's Idle Repositories.
    @ViewBuilder func repoSections(_ tree: [RepoTree.Host], byHost: Bool) -> some View {
        ForEach(tree) { host in
            if byHost {
                hostGroup(host.ref, sessions: host.sessions) { hostRepos(host) }
            } else {
                hostRepos(host)
            }
        }
    }

    /// A machine's repositories: the ones with something going on, then the rest folded into its Idle Repositories.
    @ViewBuilder func hostRepos(_ host: RepoTree.Host) -> some View {
        ForEach(lookup.projection?.busyRepositories[host.id] ?? []) { r in
            #if os(iOS)
            repoCard(r)
            #else
            repoSection(r)
            #endif
        }
        quietSection(lookup.projection?.quietRepositories[host.id] ?? [],
                     title: String(localized: "Idle Repositories"), namesMachine: false, repos: true)
    }

    /// A machine's heading and, unless the machine is folded, the sections under it (its quiet ones last). iOS: the heading is a section of its own, the sections follow it.
    /// The Mac: the heading is the header of one section that holds the machine's sections. A Mac list has no
    /// `listSectionSpacing` and puts about 24pt over every section's header; a heading in a section of its own got that
    /// band above and the next section's below (#2318, about 100pt a heading). Sections inside a section are drawn as
    /// its rows (their headers too), so the machine's repositories or spaces sit right under its heading.
    @ViewBuilder func hostGroup<Content: View>(_ ref: MachineRef, sessions: [Session],
                                                       @ViewBuilder content: () -> Content) -> some View {
        let open = !isFolded(Self.hostFoldID(ref))
        hostHeading(ref, sessions: sessions)
        if open { content() }
    }

    /// A machine's heading: its mark, name and counts; tap to fold the machine.
    func hostHeadingRow(_ ref: MachineRef, sessions: [Session]) -> some View {
        let id = Self.hostFoldID(ref)
        let m = machine(ref)
        let group = SpaceGroup(id: id, machineID: ref.id, spaceID: "-", group: ref.group, name: m?.title ?? ref.id, index: 0, sessions: sessions)
        return agentsSectionFold(title: group.name, foldID: id, folded: isFolded(id), detail: StateCounts.spoken(group),
                                 bottomPadding: Theme.Space.xs) {
            HostHeading(symbol: m?.symbol ?? Theme.Icon.machine, title: group.name, group: group)
        }
        .accessibilityIdentifier("agents.host")
    }

    /// A machine's heading: a plain row on the page's edge, a level above the headers under it. On iOS its button is a
    /// finger's height (`FoldButton`, #3753), the room it gains above its words: the row gives up that much above, so its
    /// mark stays where it was.
    func hostHeading(_ ref: MachineRef, sessions: [Session]) -> some View {
        Section {
            hostHeadingRow(ref, sessions: sessions)
                .modifier(ButtonRowInsets(edges: Self.hostHeadingInsets))
                .listRowBackground(Color.clear)
                .listRowSeparator(.hidden)
        }
        .listSectionSpacing(.custom(0))
    }

    #if os(iOS)
    /// By Repository's tree (#2531): a repository is a card of its own (a section of the grouped list; where the rows
    /// float on the page, its lines on the page). Its header folds it, and holds its actions in its long-press menu;
    /// then its worktrees, each line with its agents under it, or the agents a level in under the header when it has its
    /// main checkout alone. The agents are the display's rows, as in every other grouping (#3753).
    @ViewBuilder func repoCard(_ r: RepoTree.Repo) -> some View {
        let folded = isFolded(r.id)
        Section {
            agentsFoldTrigger(id: r.id) {
                RepoCardHeader(name: r.name, folded: folded, workspace: r.flattenedWorkspace)
            }
                .contextMenu { repoMenu(r) }
                .accessibilityIdentifier("agents.project")
                .accessibilityLabel(repositoryLabel(r, folded: folded))
                .selectionDisabled()
                .modifier(FoldAnchor(id: r.id, reader: feed.reader))
                .modifier(ButtonRowInsets(edges: rowInsets(level: 0)))
                .listRowBackground(treeBackground(false))
                .listRowSeparator(.hidden)
                .task(id: repoScope(r)) { await model.sessionLists.loadCounts(repoScope(r)) }
            if !folded {
                if r.flat {
                    agentRows(r.worktrees[0].sessions, key: r.worktrees[0].id, depth: 1)
                } else {
                    ForEach(r.worktrees) { w in treeWorktreeRows(w, project: r.name) }
                }
            }
        }
    }

    /// What the ⋯ and the to-do's mark beside a repository's header offered: when its agents are all in one herdr space
    /// (the usual case), that space's pin, mute, rename, open and to-do; otherwise Mark All as Seen.
    @ViewBuilder func repoMenu(_ r: RepoTree.Repo) -> some View {
        if let workspace = r.flattenedWorkspace { worktreeMenu(workspace) }
        let prepared = lookup.projection?.repositories[r.id]
        if let space = prepared?.space {
            SpaceHeaderMenu(group: space, isMuted: model.isMuted, rename: { renamingSpace = space }, open: { openFromList(SpaceRoute(id: space.id)) },
                            linkTodo: { linkingSpace = space }).equatable()
            agentsTodoSpaceItem(group: space)
        } else {
            RepoMenuItems(unread: prepared?.unread ?? [], all: prepared?.keys ?? []).equatable()
        }
    }

    /// A worktree in its repository's card (#2531): its line, its agents a level in, then the worktrees nested under it
    /// behind one line (Orca's child worktrees, #3075), each a level in once opened.
    @ViewBuilder func treeWorktreeRows(_ w: RepoTree.Worktree, project: String) -> some View {
        ForEach(workspaceRows(w, project: project)) { row in
            if row.toggle {
                treeChildrenLine(row.workspace, level: row.depth + 1)
            } else {
                treeWorktreeLine(row.workspace, level: row.depth + 1, parent: row.parent, project: row.project)
            }
        }
    }

    /// What a worktree's line says after its name, small: the repository of a child from another project, its branch
    /// when the name is not it, or Detached HEAD (`caution`), as its card said on the host's catalog.
    func treeDetail(_ w: RepoTree.Worktree, parent: HostWorkspace?, project: String) -> (text: String, caution: Bool)? {
        if let badge = w.repositoryBadge(parent: parent, inheritedName: project) { return (badge, false) }
        guard let target = w.workspace else { return nil }
        if !target.branch.isEmpty { return target.branch == w.name ? nil : (target.branch, false) }
        if target.workspaceKind == "git" {
            return (String(localized: "Detached HEAD") + (target.head.isEmpty ? "" : " @ " + String(target.head.prefix(7))), true)
        }
        return nil
    }

    /// A worktree's line, then (unless folded) its agents under it. One the host lists (a workspace) opens its first
    /// agent, or its page, on a tap and holds its actions in its long-press menu; its chevron folds it. One with nothing
    /// going on starts folded, as a quiet space does.
    @ViewBuilder func treeWorktreeLine(_ w: RepoTree.Worktree, level: Int, parent: HostWorkspace?, project: String) -> some View {
        let (quiet, open) = worktreeFold(w)
        let shown = !ownsTop && openedWorkspace != nil && openedWorkspace == w.workspace?.key
        let detail = treeDetail(w, parent: parent, project: project)
        Group {
            if let target = w.workspace {
                HStack(spacing: Theme.Space.xs) {
                    let line = RepoWorktreeLine(name: w.name, main: w.main, count: w.sessions.count, quiet: quiet, open: open, level: level,
                                                detail: detail?.text, caution: detail?.caution == true,
                                                offline: !target.available || !target.online, showChevron: false, pinned: target.pinnedAt != nil)
                    // The host's catalog worktrees keep the long-press menu their cards had; it reads the whole inventory,
                    // so the others go without it, as before.
                    Group {
                        if w.catalog {
                            agentsWorktreeCatalogControl(w) { line } actions: { worktreeMenu(w) }
                        } else {
                            agentsWorktreeOpen(w) { line }
                        }
                    }
                    .accessibilityIdentifier("agents.worktree")
                    if !w.sessions.isEmpty || !w.children.isEmpty {
                        // A finger's square, its chevron at the end where the header's is (#3753).
                        agentsWorktreeToggle(w) {
                            FoldChevron(folded: !open)
                                .tapTargetFrame(alignment: .trailing)
                                .contentShape(.rect)
                        }
                        .accessibilityLabel(String(localized: "workspace.toggle", defaultValue: "Expand or collapse worktree"))
                        .accessibilityIdentifier("agents.foldWorkspace")
                    }
                }
            } else {
                agentsWorktreeToggle(w) {
                    RepoWorktreeLine(name: w.name, main: w.main, count: w.sessions.count, quiet: quiet, open: open, level: level,
                                     detail: detail?.text, caution: detail?.caution == true)
                }
                .accessibilityIdentifier("agents.worktree")
            }
        }
        .modifier(FoldAnchor(id: w.id, reader: feed.reader))
        .modifier(ButtonRowInsets(edges: rowInsets(level: 0)))
        .listRowBackground(treeBackground(shown))
        .listRowSeparator(.hidden)
        // Its agents under its line at its level, as a tab's under the tab's row (#3753): the display's rows keep the
        // room they have in the other groupings.
        if open {
            if quiet {
                ForEach(lookup.projection?.rows[w.id]?.all ?? TabPanes.entries(ordered(w.sessions))) { e in entryRows(e, depth: level) }
            } else {
                agentRows(w.sessions, key: w.id, depth: level)
            }
        }
    }

    /// The worktrees nested under a worktree, behind one line as a worktree's: their count, their agents' state counts;
    /// folded until opened (remembered).
    func treeChildrenLine(_ w: RepoTree.Worktree, level: Int) -> some View {
        let id = w.childrenFoldID
        let open = !isFolded(id)
        let below = w.children.flatMap(\.treeSessions)
        return agentsFoldTrigger(id: id) {
            RepoChildrenLine(count: w.children.count, open: open,
                             group: SpaceGroup(id: id, machineID: below.first?.machineID ?? "", spaceID: "-", name: w.name, index: 0, sessions: below),
                             level: level)
        }
        .modifier(FoldAnchor(id: id, reader: feed.reader))
        .modifier(ButtonRowInsets(edges: rowInsets(level: 0)))
        .listRowBackground(treeBackground(false))
        .listRowSeparator(.hidden)
        .accessibilityIdentifier("agents.childSpaces")
    }
    #endif

    /// A repository: its agents right in its card when it has only its main checkout, else its working trees, each a
    /// row with its agents a level in under it.
    @ViewBuilder func repoSection(_ r: RepoTree.Repo) -> some View {
        repoHeader(r, folded: isFolded(r.id))
            .selectionDisabled()
            .modifier(FoldAnchor(id: r.id, reader: feed.reader))
            .listRowInsets(EdgeInsets(top: Theme.Space.sm, leading: Theme.WorkspaceSidebar.cardLeading,
                                     bottom: Theme.Space.xs, trailing: Theme.Space.s))
            .listRowBackground(Theme.WorkspaceSidebar.background).listRowSeparator(.hidden)
        if !isFolded(r.id) {
            if r.flat {
                agentRows(r.worktrees[0].sessions, key: r.worktrees[0].id)
            } else {
                ForEach(r.worktrees) { w in
                    if w.catalog {
                        WorkspaceSidebarCard(workspace: w, project: r.name, selectedSession: openedWorkspace == nil ? shownAgent : nil,
                                             selectedWorkspace: openedWorkspace, folded: { isFolded($0) }, toggle: { toggleFold($0) },
                                             open: { openWorktree($0) },
                                             selectAgent: { openFromList($0) },
                                             appeared: { s in if paginationArmed { Task { await model.sessionLists.appeared(s) } } },
                                             agentIdentifier: compact ? "agents.compactRow" : "agents.row",
                                             subtasks: { lookup.projection?.tasks[$0.key]?.map(\.session) ?? [] },
                                             ordered: { ordered($0) }) { s in
                            slotRowContent(s, context: false, inStateSection: false)
                        } actions: { worktree, agent in worktreeMenu(worktree, agent: agent) }
                        .listRowInsets(EdgeInsets(top: 0, leading: Theme.Space.xs, bottom: Theme.Space.xs, trailing: Theme.Space.xs))
                        .listRowBackground(Color.clear).listRowSeparator(.hidden)
                        .selectionDisabled()
                    } else { worktreeRows(w) }
                }
            }
        }
    }

    /// A repository's header: its name and counts; when its agents are all in one herdr space (the usual case), that
    /// space's marks, todo and ⋯ (pin, mute, rename…) are the repository's.
    func repoHeader(_ r: RepoTree.Repo, folded isFolded: Bool) -> some View {
        let prepared = lookup.projection?.repositories[r.id]
        let space = prepared?.space
        let unread = prepared?.unread ?? []
        let workspace = r.flattenedWorkspace
        return HStack(spacing: Theme.Space.xs) {
            agentsFoldTrigger(id: r.id) {
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(workspace?.main == true ? Theme.Icon.home : Theme.Icon.folder).foregroundStyle(Theme.WorkspaceSidebar.muted)
                    Text(r.name).font(Theme.WorkspaceSidebar.titleUnread).lineLimit(1)
                        .foregroundStyle(workspace?.unavailable == true ? Theme.WorkspaceSidebar.muted : Theme.WorkspaceSidebar.foreground)
                    if workspace?.latestPinnedAt != nil {
                        ThemedIcon(Theme.Icon.pinned).font(Theme.WorkspaceSidebar.meta).foregroundStyle(Theme.accent).accessibilityHidden(true)
                    }
                    Spacer(minLength: 0)
                    FoldChevron(folded: isFolded)
                }.contentShape(.rect)
            }
            .accessibilityIdentifier("agents.project")
            .accessibilityLabel(repositoryLabel(r, folded: isFolded))
            if let space {
                TodoSpaceTag(group: space) { todoID in openFromList(TodoDetailRoute(id: todoID)) }
            }
            if workspace != nil || space != nil || !unread.isEmpty {
                Menu {
                    if let workspace { worktreeMenu(workspace) }
                    if let space {
                        SpaceHeaderMenu(group: space, isMuted: model.isMuted, rename: { renamingSpace = space }, open: { openFromList(SpaceRoute(id: space.id)) },
                                        linkTodo: { linkingSpace = space }).equatable()
                    } else {
                        RepoMenuItems(unread: unread, all: prepared?.keys ?? []).equatable()
                    }
                } label: {
                    headerMenuLabel
                }
                .tint(Theme.WorkspaceSidebar.muted)
                .labelOnlyMenu()
                .accessibilityLabel("More actions for \(r.name) [Chats View 661d12]")
            }
        }
        .task(id: repoScope(r)) { await model.sessionLists.loadCounts(repoScope(r)) }
    }

    func repositoryLabel(_ repo: RepoTree.Repo, folded: Bool) -> String {
        var labels = [repo.name]
        if let workspace = repo.flattenedWorkspace {
            if workspace.main { labels.append(String(localized: "Main worktree")) }
            if workspace.latestPinnedAt != nil { labels.append(String(localized: "Pinned [Personal Agent List View fb47db]")) }
            if workspace.unavailable { labels.append(String(localized: "This computer is offline")) }
        }
        labels.append(folded ? String(localized: "Collapsed [Readiness Card ee6046]") : String(localized: "Expanded"))
        return labels.joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label"))
    }

    /// A working tree in its repository's card: its row and agents (`worktreeRow`), then the spaces nested under it
    /// behind one「N 个子项」row.
    struct WorkspaceRowEntry: Identifiable {
        var workspace: RepoTree.Worktree
        var depth: Int
        var toggle: Bool
        /// The worktree it is nested under, and the project name it inherits (the repository's, or its parent's).
        var parent: HostWorkspace? = nil
        var project = ""
        var id: String { workspace.id + (toggle ? "/children-toggle" : "") }
    }

    /// Flatten only visible branches for SwiftUI's List; the model retains every parent/child edge.
    func workspaceRows(_ root: RepoTree.Worktree, project: String = "") -> [WorkspaceRowEntry] {
        var out: [WorkspaceRowEntry] = []
        func visit(_ w: RepoTree.Worktree, depth: Int, parent: HostWorkspace?, project: String) {
            out.append(WorkspaceRowEntry(workspace: w, depth: depth, toggle: false, parent: parent, project: project))
            guard worktreeFold(w).open, !w.children.isEmpty else { return }
            out.append(WorkspaceRowEntry(workspace: w, depth: depth + 1, toggle: true))
            if !isFolded(w.childrenFoldID) {
                let inherited = w.workspace?.projectName.flatMap { $0.isEmpty ? nil : $0 } ?? project
                for child in w.children { visit(child, depth: depth + 1, parent: w.workspace ?? parent, project: inherited) }
            }
        }
        visit(root, depth: 0, parent: nil, project: project)
        return out
    }

    @ViewBuilder func worktreeRows(_ w: RepoTree.Worktree) -> some View {
        ForEach(workspaceRows(w)) { row in
            if row.toggle { childWorktreeRows(row.workspace, depth: row.depth) }
            else { worktreeRow(row.workspace, depth: row.depth) }
        }
    }

    /// Whether a working tree has nothing going on (its children included: it then folds as a quiet space does, not
    /// remembered) and whether it is open.
    func worktreeFold(_ w: RepoTree.Worktree) -> (quiet: Bool, open: Bool) {
        let quiet = lookup.projection?.quietWorktrees[w.id] ?? (quick == .all && w.treeSessions.allSatisfy { !stays($0) })
        return (quiet, !query.isEmpty || (quiet ? expandedQuiet.contains(w.id) : !isFolded(w.id)))
    }

    /// A working tree's row (⌂ for the main checkout), then its agents a level in; `depth` 1: a nested space's, under
    /// its parent's「N 个子项」. One with nothing going on (its children included) starts folded, as a quiet space does;
    /// a busy one folds from its row, remembered.
    @ViewBuilder func worktreeRow(_ w: RepoTree.Worktree, depth: Int) -> some View {
        let (quiet, open) = worktreeFold(w)
        Group {
            if w.workspace != nil {
                HStack(spacing: Theme.Space.s) {
                    agentsWorktreeOpen(w) {
                        WorktreeRow(name: w.name, main: w.main, count: w.sessions.count, quiet: false, open: open, showChevron: false)
                    }
                    .accessibilityIdentifier("agents.worktree")
                    if !w.sessions.isEmpty || !w.children.isEmpty {
                        agentsWorktreeToggle(w) {
                            FoldChevron(folded: !open)
                                .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                                .contentShape(.rect)
                        }
                        .accessibilityLabel(String(localized: "workspace.toggle", defaultValue: "Expand or collapse worktree"))
                        .accessibilityIdentifier("agents.foldWorkspace")
                    }
                }
            } else {
                agentsWorktreeToggle(w) {
                    WorktreeRow(name: w.name, main: w.main, count: w.sessions.count, quiet: quiet, open: open)
                        .padding(.leading, nested(depth))
                }
                .accessibilityIdentifier("agents.worktree")
            }
        }
        .listRowInsets(WorkspaceList.rowInsets(level: depth))
        .listRowBackground(Color.clear)
        .listRowSeparator(.hidden)
        if open {
            if quiet {
                ForEach(lookup.projection?.rows[w.id]?.all ?? TabPanes.entries(ordered(w.sessions))) { e in
                    entryRows(e, depth: depth + 1)
                }
            } else {
                agentRows(w.sessions, key: w.id, depth: depth + 1)
            }
        }
    }

    func toggleWorktree(_ w: RepoTree.Worktree) {
        let (quiet, open) = worktreeFold(w)
        if quiet {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) {
                if open { expandedQuiet.remove(w.id) } else { expandedQuiet.insert(w.id) }
            }
        } else { toggleFold(w.id) }
    }


    #if !os(iOS)
    func workspaceAgentMenu(_ s: Session) -> AgentRowMenu {
        AgentRowMenu(key: s.key, pinned: model.isPinned(s.key), muted: model.isMuted(s), looping: s.loop != nil,
                     live: s.state.isLive, terminal: s.canTerminal, renamable: s.canRename, closable: s.canClose,
                     attachable: s.canAttach, deletable: s.canDelete,
                     paneActions: NodeMenu.paneItems(s), actions: rowActions)
    }
    #endif


    @ViewBuilder func worktreeMenu(_ worktree: RepoTree.Worktree, agent: Session? = nil) -> some View {
        if let target = worktree.workspace {
            let direct = ordered(WorkspaceNavigation.directSessions(target, inventory: model.sessionsNow, catalog: workspaceCatalog.workspaces))
            let parent = workspaceCatalog.workspaces.first { $0.key == target.parentKey }
            let open: (HostWorkspace) -> Void = { target in
                if target.key == worktree.workspace?.key { openWorktree(worktree) } else { openWorktree(target) }
            }
            let hasChildren = workspaceCatalog.workspaces.contains { $0.parentKey == target.key }
            #if os(iOS)
            WorktreeSidebarMenu(workspace: target, parent: parent, sessions: direct, agent: agent, hasChildren: hasChildren,
                                handlers: rowActions,
                                open: open, newSession: { startingWorktree = $0 }, newChild: { creatingChild = $0 },
                                rename: { renamingWorktree = $0 }, delete: { deletingWorktree = WorktreeDeletionTarget($0) }).equatable()
            #else
            WorktreeSidebarMenu(workspace: target, parent: parent, sessions: direct, agent: agent, hasChildren: hasChildren,
                                menus: direct.map(workspaceAgentMenu),
                                open: open, newSession: { startingWorktree = $0 }, newChild: { creatingChild = $0 },
                                rename: { renamingWorktree = $0 }, delete: { deletingWorktree = WorktreeDeletionTarget($0) }).equatable()
            #endif
        }
    }



    /// The spaces nested under a working tree (Orca's child worktrees, #3075): one「N 个子项」row a level in, with the
    /// state counts of everything under it, folded until opened (remembered); open, each nested space as a working tree
    /// a level in.
    @ViewBuilder func childWorktreeRows(_ w: RepoTree.Worktree, depth: Int) -> some View {
        let id = w.childrenFoldID
        let open = !isFolded(id)
        let below = w.children.flatMap(\.treeSessions)
        agentsFoldTrigger(id: id) {
            ChildSpacesRow(count: w.children.count, open: open,
                           group: SpaceGroup(id: id, machineID: below.first?.machineID ?? "", spaceID: "-", name: w.name, index: 0, sessions: below), dense: true)
                .environment(\.compactList, true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .modifier(FoldAnchor(id: id, reader: feed.reader))
        .listRowInsets(WorkspaceList.rowInsets(level: depth))
        .listRowBackground(Color.clear)
        .listRowSeparator(.hidden)
        .accessibilityIdentifier("agents.childSpaces")
    }

}
