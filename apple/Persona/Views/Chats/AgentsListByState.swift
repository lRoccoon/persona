import BeautifulUI
import PersonaModuleAPI
import SwiftUI
import PersonaWire

extension AgentsList {
    // MARK: Recently active

    @ViewBuilder func recentSection(_ sessions: [Session]) -> some View {
        if !sessions.isEmpty {
            listSection {
                cappedRows(AgentListOrder.recent(sessions), key: "recent") { s in slotRow(s, context: true) }
            } header: {
                SectionHeader(title: String(localized: "Recently Used"), count: model.sessionLists.paged ? nil : sessions.count, tone: StatusPalette.idle)
            }
        }
    }

    // MARK: By state / by machine

    var order: AgentListOrder {
        AgentListOrder(isPinned: model.isPinned, isMuted: model.isMuted, byRank: quick == .all && sort == .state,
                       inLayout: quick == .all && sort == .structural, held: model.heldInList,
                       heldJustFinished: model.heldJustFinished, heldSeen: heldSeen)
    }
    /// The rows seen during this visit that keep their place (#12514): none when seen rows leave with their chat.
    var heldSeen: [SessionKey: AgentListOrder.Held] { AgentListSettings.heldSeen(model) }
    /// By Machine's machines: those with live agents, in their own order; under Recently Updated the one with the latest agent first.
    /// The list and ↑ / ↓ (`rowsInOrder`) both go by it.
    func machineOrder(_ live: [Session]) -> [Machine] { AgentListOrder.machines(machines, live: live, latestFirst: sort == .updated) }

    func latestFirst(_ groups: [SpaceGroup]) -> [SpaceGroup] {
        AgentListOrder.latestFirst(groups, date: \.sortDate, id: \.id)
    }
    func stays(_ s: Session) -> Bool { order.stays(s) }
    func rank(_ s: Session) -> Int { order.rank(s) }
    func ordered(_ list: [Session]) -> [Session] { order.ordered(list) }

    /// By Status's sections: the five phases (docs/protocol/agent-states.md "Five phases"), in rank order.
    static var stateTitles: [(key: String, title: String, tint: StatusTone)] {
        AgentPhaseSection.allCases.map { (key: $0.key, title: $0.title, tint: $0.tone) }
    }

    /// The fold ids of the sections By Status / By Machine shows now (Collapse All).
    func sectionIDs(_ sessions: [Session]) -> [String] { order.sectionIDs(sessions, byMachine: grouping == .machine) }

    func stateSectionCount(_ key: String, loaded: Int) -> Int {
        let filters: [String: AgentFilter] = ["needs": .needsYou, "working": .working]
        guard model.sessionLists.paged, let filter = filters[key] else { return loaded }
        return model.sessionLists.stateCounts?[filter] ?? 0
    }

    /// The Needs You section: one row per session that waits for the user, its cards under it (`AgentsNeedsYou`), the
    /// questions and approvals answered in place. Not while searching.
    @ViewBuilder func needsYouSection(_ needsYou: [AgentsNeedsYou.Row]) -> some View {
        if !needsYou.isEmpty && query.isEmpty {
            listSection {
                ForEach(needsYou) { row in needsYouRow(row).modifier(NeedsAnchor(unified: unified)) }
            } header: {
                SectionHeader(title: StateName.needsYou.text, count: needsYou.count, tone: StatusPalette.needsYou)
                    .searchTraceMark("needs")
                    .modifier(NeedsAnchor(unified: unified))
            }
            .id(UnifiedSidebar.needsAnchor)
        }
    }

    /// A section per phase (`AgentListOrder.section`), its rows by the view's rank; Idle starts folded, it is the long
    /// tail, and its header is its one fold: no "N more idle" row inside it as well (2026-10-31: it took two taps where
    /// the other states take one). Error, Done and Idle rows say their reason under the phase; Needs You and Working
    /// ones need no word, the section says it. The Needs You section (`needsYouSection`) comes right after Error, as the
    /// phases go (#19617): what stopped first, then what waits for the owner.
    @ViewBuilder func stateSections(_ live: [Session], needsYou: [AgentsNeedsYou.Row]) -> some View {
        let order = self.order
        let byRank = Dictionary(grouping: live, by: order.section)
        let buckets = Self.stateTitles.enumerated().map { i, t in (key: t.key, title: t.title, rows: byRank[i] ?? [], tint: t.tint) }
        // Rows read during this visit and kept in place, drawn as Seen (#12514): not counted, a section counts what is still
        // in its state, and its Clear Seen lets them go, all but the one whose chat is open (it goes when it is left). With
        // seen rows leaving with their chat, the open one counts as it always did.
        let stay = model.seenRows == .stay
        let open = model.heldInList
        ForEach(buckets, id: \.key) { b in
            let rows = order.ordered(b.rows)
            let id = "state/" + b.key
            let seen = stay ? rows.filter { order.isHeldSeen($0) && $0.key != open }.map(\.key) : []
            // As the quick filters count: not a subtask that is a row only because its parent is not drawn.
            let counted = rows.filter { !$0.isNestedSubtask && !(stay && order.isHeldSeen($0)) }.count
            if !rows.isEmpty {
                listSection(foldable: true) {
                    if isFolded(id) {
                    } else {
                        // A phase with several reasons says each row's; loops and background work stay off the rows (the chat shows them).
                        let says = b.key == AgentPhaseSection.needsYou.key || b.key == AgentPhaseSection.working.key
                        cappedRows(rows, key: id) { s in slotRow(s, context: true, inStateSection: says) }
                    }
                } header: {
                    stateSectionHeader(key: b.key, id: id, title: b.title, count: stateSectionCount(b.key, loaded: counted),
                                       tint: b.tint, rows: rows, seen: seen)
                }
                .listSectionSpacing(isFolded(id) ? .custom(0) : .default)
            }
            if b.key == AgentPhaseSection.error.key { needsYouSection(needsYou) }
        }
    }

    /// A By Status section's folding header; only Just finished attaches a context menu so the other headings keep plain
    /// button hit-testing without an empty menu wrapper.
    @ViewBuilder func stateSectionHeader(key: String, id: String, title: String, count: Int,
                                                 tint: StatusTone, rows: [Session], seen: [SessionKey]) -> some View {
        let topPadding = floating ? Theme.Space.l : Theme.Space.s
        let bottomPadding = floating ? Theme.Space.xs : Theme.Space.s
        let header = Group {
            if seen.isEmpty {
                agentsSectionFold(title: title, foldID: id, folded: isFolded(id),
                                  detail: String(localized: "\(count) [Chats View cb60bd]"),
                                  topPadding: topPadding, bottomPadding: bottomPadding) {
                    SectionHeader(title: title, count: count, tone: tint, symbol: nil)
                }
                .accessibilityIdentifier("agents.section")
            } else {
                agentsSectionFold(title: title, foldID: id, folded: isFolded(id),
                                  detail: String(localized: "\(count) [Chats View cb60bd]"),
                                  identifier: "agents.section",
                                  topPadding: topPadding, bottomPadding: bottomPadding) {
                    SectionHeader(title: title, count: count, tone: tint, symbol: nil)
                } accessory: {
                    clearSeenButton(seen)
                }
            }
        }
        .modifier(FoldAnchor(id: id, reader: feed.reader))
        if key == AgentPhaseSection.done.key {
            header.contextMenu {
                if rows.contains(where: { $0.needsSeen() }) {
                    agentsMarkSeenMenuItem(rows)
                }
            }
        } else {
            header
        }
    }

    /// One section per todo, its agents ordered; agents opened by hand (terminal or Orca) go into "Started Manually", the other
    /// unassigned ones into "Unassigned": each folded by default, open while one of them needs you or nothing is above it
    /// (`TodoAgentGroup.folded`), and listed while empty when nothing narrows the list, to say what it would hold (#6458).
    @ViewBuilder func todoSections(_ live: [Session]) -> some View {
        let keepEmpty = query.isEmpty && quick == .all && !live.isEmpty
        let todoGroups = TodosLogic.buildTodoAgentGroups(sessions: live, todos: TodoStore.shared.todos, isMuted: model.isMuted, keepEmpty: keepEmpty)
        todoGroupSections(todoGroups, mixedHosts: Set(live.compactMap(\.hostKind)).count > 1)
    }

    /// By To-do's sections for `todoGroups` (also By Pinned's last ones, for the Agents its tree does not have).
    @ViewBuilder func todoGroupSections(_ todoGroups: [TodoAgentGroup], mixedHosts: Bool) -> some View {
        ForEach(todoGroups) { g in
            let id = g.key
            let folded = g.todoID == nil ? isFolded(id, otherwise: g.folded) : isFolded(id)
            if !g.sessions.isEmpty || g.hint != nil {
                listSection(foldable: true) {
                    if !folded {
                        if g.sessions.isEmpty, let hint = g.hint {
                            groupEmptyRow(hint)
                        } else {
                            cappedRows(g.sessions, key: id) { s in slotRow(s, context: true, showHost: mixedHosts) }
                        }
                    }
                } header: {
                    // A group says what it holds with its count, for VoiceOver too: its header is one element (#6458).
                    agentsSectionFold(title: g.name, foldID: id, folded: folded, detail: [String(localized: "\(g.sessions.count) [Chats View cb60bd]"), g.hint ?? ""].filter { !$0.isEmpty }
                        .joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label")),
                                      topPadding: floating ? Theme.Space.l : Theme.Space.s,
                                      bottomPadding: floating ? Theme.Space.xs : Theme.Space.s,
                                      shown: folded) {
                        HStack(spacing: Theme.Space.sm) {
                            if compact {
                                Text(g.name).font(CompactList.sectionTitle).foregroundStyle(Color.primary).textCase(nil).lineLimit(1)
                            } else {
                                Text(g.name)
                            }
                            if let hint = g.hint { InfoTip(name: g.name, text: hint).textCase(nil) }
                            if let st = g.todoStatus {
                                agentsBadgeCount(g.sessions.count, tone: st.todoTone)
                            } else {
                                // the most urgent of its agents' states, the rule a to-do's count follows (#6458)
                                agentsBadgeCount(g.sessions.count, tone: g.mostUrgent?.tone ?? StatusPalette.idle)
                            }
                            if let todoID = g.todoID,
                                g.sessions.allSatisfy({ TodosLogic.isOnTodosHub(sessionGroup: $0.key.group, hubGroup: model.hub?.group) }) {
                                agentsOpenTodoTrigger(id: todoID) {
                                    ThemedIcon(Theme.Icon.disclosure)
                                        .font(compact ? CompactList.metaStrong : Theme.Font.body)
                                        .foregroundStyle(.secondary)
                                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                                        .contentShape(.rect)
                                }
                                .accessibilityLabel("View to-do details")
                            }
                        }
                    }
                    .accessibilityIdentifier("agents.section")
                }
                .listSectionSpacing(folded ? .custom(0) : .default)
            }
        }
    }

    /// An open group with no agents (#6458): what it would hold, in its place.
    func groupEmptyRow(_ hint: String) -> some View {
        Text(hint)
            .font(compact ? CompactList.meta : Theme.Font.caption)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
            .listRowInsets(rowInsets(level: 0))
            .listRowBackground(floating ? Color.clear : nil)
            .listRowSeparator(.hidden)
            .accessibilityIdentifier("agents.groupEmpty")
    }

    /// By Pinned (#4352, `DirectionAgentSections`) from the hub's tree; nil without one.
    func directionLayout(_ live: [Session]) -> DirectionAgentSections? {
        guard let tree = model.directionTree else { return nil }
        return DirectionAgentSections.build(tree, shown: live, known: Set(model.sessionsNow.map(\.key)),
                                            group: model.hub?.group ?? "", filtering: quick != .all || !query.isEmpty,
                                            isMuted: model.isMuted)
    }

    /// By Pinned: a section per direction of the hub's tree, headed by its name and 「在做 N · 等你 N」, folding as a
    /// to-do's section does; in it each to-do's row (its state; a tap opens its card), its Agents a level in under it
    /// and their sub-Agents further in. Then By To-do's Started Manually and Unassigned for the Agents the tree does not
    /// have. Without a tree (it is being read), By To-do.
    @ViewBuilder func directionSections(_ live: [Session]) -> some View {
        if let layout = directionLayout(live) {
            let mixedHosts = Set(live.compactMap(\.hostKind)).count > 1
            ForEach(layout.entries) { e in
                let folded = isFolded(e.key)
                let title = model.directionTitle(e.direction)
                listSection(foldable: true) {
                    if !folded {
                        ForEach(e.tasks) { t in
                            directionTaskRow(t.task)
                            ForEach(t.lines) { l in
                                if let s = l.session {
                                    slotRow(s, context: true, showHost: mixedHosts, depth: l.depth + 1)
                                } else {
                                    directionAgentLine(l)
                                }
                            }
                        }
                    }
                } header: {
                    agentsSectionFold(title: title, foldID: e.key, folded: folded, detail: e.direction.counts.label ?? "",
                                      topPadding: floating ? Theme.Space.l : Theme.Space.s,
                                      bottomPadding: floating ? Theme.Space.xs : Theme.Space.s) {
                        HStack(spacing: Theme.Space.sm) {
                            if compact {
                                Text(title).font(CompactList.sectionTitle).foregroundStyle(Color.primary).textCase(nil).lineLimit(1)
                            } else {
                                Text(title).lineLimit(1)
                            }
                            DirectionCountsLine(direction: e.direction).textCase(nil)
                        }
                    }
                }
                .listSectionSpacing(folded ? .custom(0) : .default)
            }
            todoGroupSections(layout.others, mixedHosts: mixedHosts)
        } else {
            todoSections(live)
        }
    }

    /// A to-do under a direction: its title and its state in words; a tap opens its card.
    func directionTaskRow(_ task: DirectionTree.TaskNode) -> some View {
        agentsOpenTodoTrigger(id: task.id) {
            HStack(spacing: compact ? CompactList.gap : Theme.Space.s) {
                ThemedIcon(Theme.Icon.todo)
                    .font(compact ? CompactList.metaStrong : Theme.Font.secondaryMedium)
                    .foregroundStyle(.secondary)
                    .scaledFrame(width: compact ? CompactList.mark : Theme.Size.iconS)
                Text(task.displayTitle).font(compact ? CompactList.title : Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                Spacer(minLength: Theme.Space.xs)
                DirectionTaskStateWord(state: task.state)
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.captionStrong).foregroundStyle(.tertiary)
            }
            .scaledFrame(minHeight: Theme.Size.tapTarget)
            .contentShape(.rect)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel([task.displayTitle, task.state.text]
            .joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label")))
        .accessibilityHint(String(localized: "View to-do details"))
        .accessibilityAddTraits(.isButton)
        .accessibilityIdentifier("agents.direction.task")
        .listRowInsets(rowInsets(level: 0))
        .listRowBackground(floating ? Color.clear : nil)
        .listRowSeparator(floating ? .hidden : .automatic)
    }

    /// An Agent the tree has and the list does not (a sub-Agent inside a session): its state from the tree, its title; a
    /// tap opens it.
    func directionAgentLine(_ l: DirectionAgentSections.Line) -> some View {
        let state = l.node.agentState
        let title = l.node.title.isEmpty ? (l.node.agent.isEmpty ? String(localized: "Agent") : l.node.agent) : l.node.title
        return agentsOpenSessionTrigger(key: l.key) {
            HStack(spacing: compact ? CompactList.gap : Theme.Space.s) {
                StatusDot(state: state)
                Text(title).font(compact ? CompactList.title : Theme.Font.secondary).foregroundStyle(Color.primary).lineLimit(1)
                Spacer(minLength: Theme.Space.xs)
                // Not the dot's color alone (HIG-040): every state says itself in words too.
                Text(state.label).font(Theme.Font.caption).foregroundStyle(state.tone.text).lineLimit(1)
            }
            .padding(.leading, nested(l.depth + 1))
            .scaledFrame(minHeight: Theme.Size.tapTarget)
            .contentShape(.rect)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel([title, state.label]
            .joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label")))
        .accessibilityAddTraits(.isButton)
        .accessibilityIdentifier("agents.direction.agent")
        .listRowInsets(rowInsets(level: l.depth + 1))
        .listRowBackground(floating ? Color.clear : nil)
        .listRowSeparator(floating ? .hidden : .automatic)
    }

    /// An app section's spoken counts: the state counts, then the offline agents, which they leave out.
    static func appDetail(_ group: SpaceGroup) -> String {
        let offline = group.sessions.filter { $0.state == .offline }.count
        return ([StateCounts.spoken(group)].filter { !$0.isEmpty } + (offline > 0 ? [String(localized: "\(offline) \(AgentState.offline.label)")] : []))
            .joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label"))
    }

    /// By App (#3756): a section per app (`AppGroups`) with its running and offline agents by project, the latest first; each folds
    /// as a machine's section does, its state counts on its title.
    @ViewBuilder func appSections(_ sessions: [Session]) -> some View {
        ForEach(lookup.projection?.apps ?? AppGroups.build(sessions)) { app in
            let machines = Set(app.projects.compactMap(\.machine))
            let group = SpaceGroup(id: app.id, machineID: "", spaceID: "-", name: app.title, index: 0, sessions: app.sessions)
            listSection(foldable: true) {
                if !isFolded(app.id) {
                    if app.showsProjects {
                        // As the desktop apps' sidebars: a project, then its sessions a level in (`AppGroups.projects`).
                        ForEach(app.projects) { project in
                            appProjectRow(project, machine: machines.count > 1 ? project.machine.flatMap { machine($0)?.title ?? $0.id } : nil)
                            if !isFolded(project.id) {
                                // Other's agents keep where they run on their rows: they share no folder.
                                cappedRows(project.sessions, key: project.id, depth: 1, cap: AgentRowCap.projectRows) { s in
                                    slotRow(s, context: project.isOther, depth: 1)
                                }
                            }
                        }
                    } else {
                        cappedRows(app.sessions, key: app.id) { s in slotRow(s, context: true) }
                    }
                }
            } header: {
                agentsSectionFold(title: app.title, foldID: app.id, folded: isFolded(app.id), detail: Self.appDetail(group),
                                  topPadding: floating ? Theme.Space.l : Theme.Space.s,
                                  bottomPadding: floating ? Theme.Space.xs : Theme.Space.s) {
                    AppSectionHeader(app: app, counts: group)
                }
                .accessibilityIdentifier("agents.section")
            }
            .listSectionSpacing(isFolded(app.id) ? .custom(0) : .default)
        }
    }

    /// A project's heading in a By App section (`AppProjectRow`): tap to fold its sessions.
    func appProjectRow(_ project: AppProject, machine: String?) -> some View {
        agentsFoldTrigger(id: project.id) {
            AppProjectRow(project: project, folded: isFolded(project.id), machine: machine)
        }
        .modifier(FoldAnchor(id: project.id, reader: feed.reader)) // stays put as it folds, as a tab's row
        .listRowInsets(compact ? rowInsets(level: 0) : floating ? Self.tabCapsuleInsets(level: 0) : nil)
        .listRowBackground(floating ? AgentRowBackground.clear : nil)
        .listRowSeparator(floating ? .hidden : .automatic)
        .accessibilityIdentifier("agents.appProject")
    }

    /// One section per machine, its agents by state; idle ones fold like in a space.
    @ViewBuilder func machineSections(_ live: [Session]) -> some View {
        ForEach(machineOrder(live), id: \.ref) { m in
            let rows = ordered(live.filter { $0.machineRef == m.ref })
            let id = "machine/" + m.ref.path
            let group = SpaceGroup(id: "m-" + m.ref.path, machineID: m.id, spaceID: "-", group: m.group, name: m.title, index: 0, sessions: rows,
                                   aggregate: model.sessionLists.aggregate(machineScope(m)), bounded: model.sessionLists.isPaged(m.group))
            listSection(foldable: true) {
                if !isFolded(id) {
                    if quick == .all {
                        cappedRows(rows.filter(stays), key: id) { s in slotRow(s, context: true) }
                        foldedRows(rows.filter { !stays($0) }, key: "machine-" + m.ref.path, label: String(localized: "Idle"))
                    } else {
                        cappedRows(rows, key: id) { s in slotRow(s, context: true) }
                    }
                }
            } header: {
                agentsSectionFold(title: m.title, foldID: id, folded: isFolded(id), detail: StateCounts.spoken(group),
                                  topPadding: floating ? Theme.Space.l : Theme.Space.s,
                                  bottomPadding: floating ? Theme.Space.xs : Theme.Space.s) {
                    MachineSectionHeader(machine: m, group: group)
                }
                .accessibilityIdentifier("agents.section")
                .task(id: machineScope(m)) { await model.sessionLists.loadCounts(machineScope(m)) }
            }
            .listSectionSpacing(isFolded(id) ? .custom(0) : .default)
        }
    }

    /// A long run of rows: the first `rowCap`, then "Show All N" (open until the list's view is rebuilt).
    @ViewBuilder func cappedRows<Item: Identifiable, Row: View>(_ items: [Item], key: String, depth: Int = 0, cap: Int = AgentRowCap.rows,
                                                                       @ViewBuilder row: @escaping (Item) -> Row) -> some View {
        let key = "all:" + key
        // Under a quick filter or a search every row it leaves shows: what was asked for, and already few.
        if let cap = AgentRowCap.capped(items.count, cap: cap), query.isEmpty, quick == .all, !model.sessionLists.paged {
            if expandedIdle.contains(key) {
                ForEach(items) { row($0) }
                showAllRow(items.count, key: key, depth: depth, open: true)
            } else {
                ForEach(items.prefix(cap)) { row($0) }
                showAllRow(items.count, key: key, depth: depth, open: false)
            }
        } else {
            ForEach(items) { row($0) }
        }
    }

    /// The list's last row: Show All N folded, Show Less open, N the run's whole length (3.10.1 `.all`, #23900).
    func showAllRow(_ count: Int, key: String, depth: Int, open: Bool) -> some View {
        agentsShowAllTrigger(key: key, open: open) {
            HStack(spacing: compact ? CompactList.gap : Theme.Space.s) {
                DisclosureLabel(kind: .all(count), open: open)
                Spacer(minLength: 0)
            }
            .contentShape(.rect)
            .padding(.leading, nested(depth))
            .modifier(TreeIndent(level: repoTree ? depth : 0))
            .modifier(ButtonRowLabel(edges: rowInsets(level: depth)))
        }
        .modifier(ButtonRowInsets(edges: rowInsets(level: depth)))
        .listRowBackground(rowBackground(tree: repoTree, floating: floating))
        .listRowSeparator(floating || repoTree ? .hidden : .automatic)
        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
        .accessibilityIdentifier(open ? "agents.collapse" : "agents.showAll")
    }

    /// Quiet rows behind one "N more…" row (always open while searching).
    @ViewBuilder func foldedRows(_ rows: [Session], key: String, label: String, inStateSection: Bool = false) -> some View {
        if !rows.isEmpty {
            if expandedIdle.contains(key) || !query.isEmpty {
                ForEach(rows) { s in slotRow(s, context: true, inStateSection: inStateSection) }
                if query.isEmpty { collapseRow(String(localized: "Hide \(rows.count) \(label)"), key: key) }
            } else {
                expandRow(rows, key: key)
            }
        }
    }

    /// "N more idle": the idle agents behind one row.
    func expandRow(_ rows: [Session], key: String, depth: Int = 0) -> some View {
        agentsExpandIdleTrigger(key: key) {
            if repoTree {
                treeIdleLine(rows, level: depth)
            } else {
                Group { if compact { CompactFoldRow(sessions: rows) } else { IdleFoldRow(sessions: rows) } }
                    .padding(.leading, nested(depth))
                    .modifier(ButtonRowLabel(edges: rowInsets(level: depth)))
            }
        }
        .modifier(ButtonRowInsets(edges: rowInsets(level: depth)))
        .listRowBackground(rowBackground(tree: repoTree, floating: floating))
        .listRowSeparator(floating || repoTree ? .hidden : .automatic)
        .accessibilityIdentifier("agents.idleFold")
    }

    /// By Repository's tree (#2531): the idle agents' quiet line, or (`title`) the one that folds them again.
    @ViewBuilder func treeIdleLine(_ rows: [Session], level: Int, title: String? = nil) -> some View {
        #if os(iOS)
        RepoIdleLine(sessions: rows, level: level, title: title)
        #endif
    }

    func collapseRow(_ title: String, key: String, depth: Int = 0) -> some View {
        agentsCollapseIdleTrigger(key: key) {
            Group {
                if repoTree {
                    treeIdleLine([], level: depth, title: title)
                } else if compact {
                    CompactCollapseRow(title: title)
                } else {
                    Label(title, systemImage: Theme.Icon.collapse).font(Theme.Font.secondaryMedium).lineLimit(1)
                }
            }
            .padding(.leading, nested(depth))
        }
        // A button in the list's own style is its whole row; the tree's line has its own room (`RepoTreeLine`).
        .modifier(ButtonRowInsets(edges: rowInsets(level: depth), on: repoTree))
        .listRowBackground(rowBackground(tree: repoTree, floating: floating))
        .listRowSeparator(floating || repoTree ? .hidden : .automatic)
        .accessibilityIdentifier("agents.collapse")
    }

    /// A row's edges in Compact List and the capsules, `level` levels in: under a working tree, under a tab's starter, or both.
    /// Nil: the grouped list's own, the row's content moved in instead (`nested`). By Repository on iOS: the edges its
    /// display gives a row at the top level; its rows move themselves in by the tree's levels (`TreeIndent`, #3753).
}
