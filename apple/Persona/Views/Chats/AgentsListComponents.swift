import BeautifulUI
import SwiftUI
import PersonaWire

/// Concrete row background replacing `AnyView?` in `AgentsList` rows (P6: no `AnyView` in list rows).
enum AgentRowBackground: View, Equatable {
    case clear
    case repoSelected
    case groupedCard

    var body: some View {
        switch self {
        case .clear: Color.clear
        case .repoSelected:
            #if os(iOS)
            RepoTreeSelected()
            #else
            Color.clear
            #endif
        case .groupedCard: Theme.groupedCard
        }
    }

    static func resolve(tree: Bool, selected: Bool, floating: Bool) -> AgentRowBackground? {
        if tree {
            #if os(iOS)
            if floating { return .clear }
            return selected ? .repoSelected : .groupedCard
            #else
            return nil
            #endif
        }
        return floating ? .clear : nil
    }
}

/// A view drawn again only when its `key` changes or what its body watches does (its `==`).
struct KeyedRow<Key: Equatable & Sendable, Content: View>: View, Equatable {
    nonisolated let key: Key
    @ViewBuilder let content: () -> Content

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("KeyedRow") // an Agents row built again (`RenderBudgetTests`)
        #endif
        content()
    }

    nonisolated static func == (a: Self, b: Self) -> Bool { a.key == b.key }
}

/// One row of the Agents list, drawn from its agent as it is now (`AgentsFeed.Row`). It tells `reader` where it is,
/// so the row being read stays put when the list's structure changes around it.
struct FeedRow<Content: View>: View {
    let row: AgentsFeed.Row
    let reader: ReaderAnchor
    @ViewBuilder let content: (Session, AgentTime) -> Content

    var body: some View {
        let id = row.session.id
        content(row.session, row.time)
            .onGeometryChange(for: CGFloat.self) { $0.frame(in: .global).minY.rounded() } action: { reader.row(id, top: $0) } // perf-ok: quantized single-axis Y into unobserved ReaderAnchor; invariant to horizontal slides
            .onDisappear { reader.gone(id) }
    }
}

/// A fold's header in the Agents list: tells `reader` where it is (as a row does, `FeedRow`) and is a target for its
/// `reveal`, so the header tapped stays put while its section opens or folds (`ReaderAnchor.keep`).
struct FoldAnchor: ViewModifier {
    let id: String
    let reader: ReaderAnchor

    func body(content: Content) -> some View {
        content
            .id(id)
            .onGeometryChange(for: CGFloat.self) { $0.frame(in: .global).minY.rounded() } action: { reader.row(id, top: $0) } // perf-ok: quantized single-axis Y into unobserved ReaderAnchor; invariant to horizontal slides
            .onDisappear { reader.gone(id) }
    }
}


/// A fold header's chevron in the agents list: the shared one (`DisclosureChevron`, 3.10.1: right while folded, down
/// open) in the list's heavy label weight and the accent, as every section's fold (`DisclosureSection`; the owner chose
/// this on 2026-12-08, #23900), so a group's header never reads as a row that opens a page.
struct FoldChevron: View {
    var folded: Bool
    var body: some View {
        DisclosureChevron(open: !folded)
            .font(Theme.Font.labelHeavy)
            .foregroundStyle(Theme.accent)
    }
}

struct SpaceRoute: Hashable { var id: String }

/// Section header of a space: name, machine and a count per state; tapping it folds the space (the counts stay).
struct SpaceHeader: View {
    var group: SpaceGroup
    var machine: Machine?
    var showMachine: Bool
    var pinned = false
    /// Muted with agents running: quieter than the busy spaces, not fainter than the idle ones.
    var muted = false
    var folded = false
    /// A mark before the name: a repository's folder (By Repository).
    var symbol: String? = nil
    @Environment(\.compactList) private var compact

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("SpaceHeader")
        #endif
        CountsHeading {
            // Compact List's titles are big enough to tell a repository from a space: no mark (it cut a short name, "weat…").
            if let symbol, !compact {
                ThemedIcon(symbol).font(Theme.Font.label).foregroundStyle(Color.secondary)
            }
            if compact {
                // Compact List: the space is the title over its rows (Color.primary: a header dims `.primary` a level).
                group.headingText(CompactList.sectionTitle).foregroundStyle(Color.primary).textCase(nil).lineLimit(1)
            } else {
                group.headingText(Theme.Font.sectionHeader).foregroundStyle(.secondary).textCase(nil).lineLimit(1)
            }
            let small = compact ? CompactList.meta : Theme.Font.label
            if pinned { ThemedIcon(Theme.Icon.pinned).font(small).foregroundStyle(Theme.accent).accessibilityLabel("Pinned [Personal Agent List View fb47db]") }
            if muted { ThemedIcon(Theme.Icon.muted).font(small).foregroundStyle(Color.secondary).accessibilityLabel("Muted [Chats View b66705]") }
            if showMachine, let machine {
                Text(machine.title).font(small).foregroundStyle(Color.secondary).textCase(nil).lineLimit(1)
            }
        } counts: {
            StateCounts(group: group).opacity(muted ? 0.6 : 1)
        } trailing: {
            FoldChevron(folded: folded)
        }
        .contentShape(.rect)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel([group.headingLabel, folded ? String(localized: "Collapsed [Readiness Card ee6046]") : String(localized: "Expanded"),
                             pinned ? String(localized: "Pinned [Personal Agent List View fb47db]") : "", muted ? String(localized: "Muted [Chats View b66705]") : "",
                             showMachine ? machine?.title ?? "" : "", StateCounts.spoken(group)]
            .filter { !$0.isEmpty }.joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label")))
        .accessibilityAddTraits(.isButton)
    }
}

extension SpaceGroup {
    @MainActor func headingText(_ font: Font) -> Text {
        let title = Text(name).font(font)
        guard let qualifier = projectFolder?.qualifier else { return title }
        return Text("\(title)\(Text(" · " + qualifier).font(font).fontWeight(.regular).foregroundColor(.secondary))")
    }
}

struct StateCounts: View {
    var group: SpaceGroup
    @Environment(\.compactList) private var compact

    /// "3 need you, 12 working, 35 unread, 4 idle" for VoiceOver (and the UI tests).
    nonisolated static func spoken(_ group: SpaceGroup) -> String {
        let waiting = group.waitingInBackground
        let idle = group.count(.idle) + group.count(.unknown) - waiting
        return ([AgentState.needsYou, .working, .unread].compactMap { st in group.count(st) > 0 ? String(localized: "\(group.count(st)) \(st.label)") : nil }
            + (waiting > 0 ? ["\(waiting) \(String(localized: "Waiting in the background"))"] : [])
            + (idle > 0 ? [String(localized: "\(idle) idle")] : [])).joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label"))
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("StateCounts")
        #endif
        HStack(spacing: Theme.Space.sm) {
            ForEach([AgentState.needsYou, .working, .unread], id: \.self) { st in
                let n = group.count(st)
                if n > 0 {
                    HStack(spacing: Theme.Space.xs) {
                        Circle().fill(st.color).scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                        Text("\(n)").font((compact ? CompactList.metaStrong : Theme.Font.labelHeavy).monospacedDigit())
                            .foregroundStyle(Color.secondary)
                            .contentTransition(.numericText(value: Double(n)))
                    }
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel("\(n) \(st.label)")
                }
            }
            // Waiting in the Background (#6045): its clock and a number, after Working's.
            let waiting = group.waitingInBackground
            if waiting > 0 {
                HStack(spacing: Theme.Space.xs) {
                    ThemedIcon(Theme.Icon.backgroundWaiting).font(Theme.Font.caption).imageScale(.small)
                        .foregroundStyle(StatusPalette.backgroundWaiting.dot)
                    Text("\(waiting)").font((compact ? CompactList.metaStrong : Theme.Font.labelHeavy).monospacedDigit())
                        .foregroundStyle(Color.secondary)
                        .contentTransition(.numericText(value: Double(waiting)))
                }
                .accessibilityElement(children: .ignore)
                .accessibilityLabel("\(waiting) \(String(localized: "Waiting in the background"))")
            }
            // Idle as a gray dot and a number like the others: "4 idle" wrapped to two lines in a busy header.
            let idle = group.count(.idle) + group.count(.unknown) - waiting
            if idle > 0 {
                HStack(spacing: Theme.Space.xs) {
                    Circle().fill(Color.secondary.opacity(0.45)).scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                    Text("\(idle)").font((compact ? CompactList.metaStrong : Theme.Font.labelStrong).monospacedDigit())
                        .foregroundStyle(Color.secondary)
                        .contentTransition(.numericText(value: Double(idle)))
                }
                .accessibilityLabel("\(idle) idle")
            }
        }
        .lineLimit(1)
        .fixedSize()
    }
}

/// A heading's name and its agents' state counts: side by side; the counts on a line of their own under the name when
/// the name would be left under half the width (`BesideOrUnder`). `StateCounts` never gives up width, and beside them a
/// narrow phone left the name none at all (#1658). `trailing` (the fold chevron) stays on the name's line.
struct CountsHeading<Name: View, Counts: View, Trailing: View>: View {
    var spacing: CGFloat = Theme.Space.s
    @ViewBuilder var name: Name
    @ViewBuilder var counts: Counts
    @ViewBuilder var trailing: Trailing

    var body: some View {
        BesideOrUnder(gap: spacing * 2 + Theme.Space.xs, tailGap: spacing) {
            // Each part is one view for the layout, its own pieces side by side as in a row.
            HStack(spacing: spacing) { name }
            HStack(spacing: spacing) { counts }
            HStack(spacing: spacing) { trailing }
        }
    }
}

extension CountsHeading where Trailing == EmptyView {
    init(spacing: CGFloat = Theme.Space.s, @ViewBuilder name: () -> Name, @ViewBuilder counts: () -> Counts) {
        self.init(spacing: spacing, name: name, counts: counts, trailing: { EmptyView() })
    }
}

/// An agent row's words and its time (with the source under it): the time at the row's end; under the words when
/// beside them it would leave the title under 70% of the width (its words stay on one line, so they get the whole row when stacked) (`BesideOrUnder`, #1658). Outside `SlotRow`, whose
/// equality is its stored values.
struct TimeBesideOrUnder<Words: View, Time: View>: View {
    @ViewBuilder var words: Words
    @ViewBuilder var time: Time

    var body: some View {
        BesideOrUnder(alignment: .firstTextBaseline, minShare: 0.7) {
            words
            time
        }
    }
}

/// Small "Bot" mark on a bot's session row whenever it stays in the Agents list (Bots hidden, not yet loaded, no Bots
/// row, non-Home bot chat, or search results; #42034). Uses the Bots icon and wording, spoken by VoiceOver.
struct SessionBotMark: View {
    var body: some View {
        Chip(text: String(localized: "Bot"), symbol: Theme.Icon.personalAgents, look: .neutral, compact: true)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(String(localized: "Bot"))
            .accessibilityIdentifier("agents.row.bot")
    }
}


/// A quiet repository's narrow reader: opening a chat redraws its row, not the Agents list's body (P5), and the
/// projection's membership dictionary makes the selection an O(1) lookup (P4).
struct QuietRepositorySelection<Content: View>: View {
    @Environment(AppModel.self) private var model
    var group: String
    var membership: [SessionKey: String]
    var expandedQuiet: Set<String>
    var forceExpanded: Bool
    var enabled: Bool
    @ViewBuilder var content: (Bool) -> Content

    var body: some View {
        let open = enabled ? model.visibleSession : nil
        let selected = AgentListProjection.selectedQuietRepositoryID(open: open, membership: membership,
            expandedQuiet: expandedQuiet, forceExpanded: forceExpanded) == group
        content(selected)
    }
}

/// When an agent last moved (`updatedAt`), followed apart from the rest of it: a working agent's moves on every step,
/// and only its row's time shows it (docs/apple/ios-state.md「Step 2」).
@Observable final class AgentTime: Equatable {
    var updatedAt: Date?
    init(_ updatedAt: Date?) { self.updatedAt = updatedAt }
    nonisolated static func == (a: AgentTime, b: AgentTime) -> Bool { a === b }
}


/// The idle agents of a busy space folded into one line: count plus their tab names.
struct IdleFoldRow: View {
    var sessions: [Session]

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.idleFold)
                .foregroundStyle(.secondary)
            Text("\(sessions.count) more idle")
                .font(Theme.Font.secondaryMedium)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .fixedSize()
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.xs) {
                    ForEach(sessions.prefix(6)) { s in Chip(text: s.slotLabel ?? s.displayTitle) }
                }
            }
            .allowsHitTesting(false)
            .mask(LinearGradient(colors: [.black, .black, .clear], startPoint: .leading, endPoint: .trailing))
        }
        .padding(.vertical, Theme.Space.xs)
        .contentShape(.rect)
        // One element: on the stack alone the label went to each of its three children (read out three times, #405).
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("Show \(sessions.count) idle agents")
    }
}

/// A space where every agent is idle: one compact line, expandable.
struct QuietSpaceRow: View {
    var group: SpaceGroup
    var machine: Machine?
    var showMachine: Bool
    /// A repository (By Repository's Idle Repositories), not a space: its folder.
    var repo = false
    @Environment(AgentsFeed.self) private var feed: AgentsFeed?

    var body: some View {
        HStack(spacing: Theme.Space.m) {
            ThemedIcon(repo ? Theme.Icon.folder : Theme.Icon.space).foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                group.headingText(Theme.Font.heading).lineLimit(1)
                Text([showMachine ? machine?.title : nil, String(localized: "\(group.sessions.count) agents"),
                      group.sessions.compactMap(\.slotLabel).prefix(3).joined(separator: " · ")]
                    .compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · "))
                    .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            Text(WhenText.text(of: group.updatedAt(feed))).font(Theme.Font.label).foregroundStyle(.secondary)
        }
    }
}



/// A quiet space's card title (`quietSpaceCard`, the BeautifulUI style): the space, where and how many, when, and the
/// chevron that turns as it opens; the card's top when open, the whole card when closed.
struct QuietSpaceCardHead: View {
    var group: SpaceGroup
    var machine: Machine?
    var showMachine: Bool
    var open: Bool
    /// A repository (By Repository's Idle Repositories), not a space: its folder.
    var repo = false
    var selected = false
    @Environment(AgentsFeed.self) private var feed: AgentsFeed?

    var body: some View {
        TaskRow(TaskItem(id: group.id, title: group.name,
                         subtitle: [group.projectFolder?.qualifier, showMachine ? machine?.title : nil, String(localized: "\(group.sessions.count) agents"),
                                    group.sessions.compactMap(\.slotLabel).prefix(3).joined(separator: " · ")]
                            .compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · "),
                         status: .pending(step: 0)),
                shape: .list(first: true, last: !open), accessory: .none, titleLines: 1, subtitleLines: 1) {
            ThemedIcon(repo ? Theme.Icon.folder : Theme.Icon.space).font(Theme.Font.body).foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.icon)
        } trailing: {
            HStack(spacing: Theme.Space.s) {
                Text(WhenText.text(of: group.updatedAt(feed))).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                FoldChevron(folded: !open)
            }
        } detail: {
            EmptyView()
        }
        .accessibilityElement(children: .combine)
        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
        .accessibilityAddTraits(selected ? .isSelected : [])
    }
}

/// A session that is no longer running (resumable by sending a message).
/// Used by the machine detail page.
struct SessionRow: View {
    @Environment(AppModel.self) private var model
    var session: Session
    var machine: Machine?
    var showMachine = true
    var preferHerdrTabName = false

    var body: some View {
        HStack(alignment: .top, spacing: Theme.Space.m) {
            // The avatar's color is the state: no dot on its corner nor beside the title (2026-10-31, three said it once).
            SessionAvatar(machine: machine, state: session.state, dot: false)
            SlotRow(session: session, pendingTitle: model.pendingAgentTitle(session.key), dot: false, preferHerdrTabName: preferHerdrTabName).equatable()
        }
    }
}


/// A machine's section header in Develop grouped by machine: its name, whether it is online, state counts.
struct MachineSectionHeader: View {
    var machine: Machine
    var group: SpaceGroup
    @Environment(\.compactList) private var compact

    var body: some View {
        CountsHeading {
            ThemedIcon(machine.symbol).foregroundStyle(machine.online ? Theme.accent : .secondary)
            if compact {
                Text(machine.title).font(CompactList.sectionTitle).foregroundStyle(Color.primary).textCase(nil).lineLimit(1)
            } else {
                Text(machine.title).font(Theme.Font.sectionHeader).foregroundStyle(.secondary).textCase(nil).lineLimit(1)
            }
            if !machine.online {
                Text("Offline [Machine Entity be1b4f]").font(Theme.Font.labelStrong).foregroundStyle(.secondary).textCase(nil)
            }
        } counts: {
            StateCounts(group: group)
        }
    }
}

