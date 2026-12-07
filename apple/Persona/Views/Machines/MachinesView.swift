import PersonaKit
import SwiftUI
import PersonaWire

/// The machine pages are pushed by value (MachineListRoute, MachineDetailRoute) and so are the chats they open
/// (SessionKey): a page pushed with `NavigationLink { … }` that pushes by value puts the new page *under* itself, so a
/// tap seemed to do nothing (Settings › Machines › a card; Machine Details › an agent). Every stack that shows them registers both.
struct MachineListRoute: Hashable, Sendable {
    var section: ResourcesSection? = nil
    init(section: ResourcesSection? = nil) { self.section = section }
}
struct MachineDetailRoute: Hashable {
    var ref: MachineRef
    init(_ ref: MachineRef) { self.ref = ref }
    /// A machine of the default group, or "group|id" (launch arguments).
    init(id: String) { ref = MachineRef(path: id) }
}

/// What brings a machine to the top of Machines (docs/server/machines.md「App」), most pressing first: it is offline, a value is
/// too high or the node reports a machine problem (#20496, with its own severity), an agent there needs you, its personad
/// is not the hub's build.
enum MachineConcern: Int, Comparable {
    case pending, offline, critical, warning, needsYou, mismatch

    static func < (a: Self, b: Self) -> Bool { a.rawValue < b.rawValue }

    /// `alert`: the worst of the machine's latest values and problems (`MetricAlert.of`); `waiting`: its agents that need you.
    static func of(_ m: Machine, alert: MetricLevel, waiting: Int) -> MachineConcern? {
        if m.isPending { return .pending } // waits for It's Mine: first of all
        if !m.online { return .offline }
        if alert == .critical { return .critical }
        if alert == .warning { return .warning }
        if waiting > 0 { return .needsYou }
        if m.nodeMismatch == true || m.deploying == true { return .mismatch }
        return nil
    }

    /// The machines with a concern first, most pressing first; the same concern and the rest keep the hub's order, so a
    /// card moves only when what it shows changes.
    static func ordered(_ machines: [Machine], by concern: (Machine) -> MachineConcern?) -> [Machine] {
        machines.enumerated()
            .map { (rank: concern($0.element)?.rawValue ?? Int.max, index: $0.offset, machine: $0.element) }
            .sorted { ($0.rank, $0.index) < ($1.rank, $1.index) }
            .map(\.machine)
    }
}

/// A machine's live agents by what they need: Needs You, Working, and Idle for the rest (finished, seen, unknown, and
/// waiting in the background: `Session.countedState`).
struct AgentTally: Equatable {
    var needsYou = 0
    var working = 0
    var idle = 0

    init(_ sessions: [Session]) {
        for s in sessions {
            switch s.countedState {
            case .needsYou: needsYou += 1
            case .working: working += 1
            default: idle += 1
            }
        }
    }
}

/// Resources (#21802, docs/web/web.md "Resources"): computers, token usage and subscription quotas in one place. The
/// phone layout picked for it (#23628): three summary tiles side by side (today's tokens with pace against a usual day,
/// the computers, the tightest quota), then a segmented control showing one section at a time: Token Usage, Computers
/// or Subscription Quotas. A tile's tap switches to its section.
struct MachinesView: View {
    var settingsScope: Bool
    var initialSection: ResourcesSection?
    /// The section on show: the route's, else Computers in Settings (its computers are the assistant's own) and Token
    /// Usage elsewhere. Kept while the page lives, however the route that pushed it was built.
    @State private var section: ResourcesSection
    @State private var settingsContext: AssistantSettingsRequestScope?
    @State private var settingsMachines: [Machine] = []
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase
    @Environment(\.tabIsActive) private var inFront
    @State private var metricsLoader = MachineMetricsLoader()
    @State private var tokenUsage = TokenUsageModel()
    @State private var projectRange = 2
    @State private var pickedDay: String?
    @State private var pickedHour: HeatGrid.Cell?
    private var metrics: [MachineRef: MachineMetrics] { metricsLoader.metrics }
    /// The groups whose hub keeps no metrics (404: before machine monitoring): their cards have no CPU / memory / network.
    private var unmonitoredGroups: Set<String> { metricsLoader.unmonitoredGroups }
    /// Add Computer is up.
    @State private var adding: AddComputerRequest?
    /// The disk usage map a card's Disk almost full chip opened (pushed from here: the chip sits inside the card's link).
    @State private var usageMap: MachineUsageMapRoute?
    /// The limit sheet a card's Too many processes / Too many open files chip opened (#20496).
    @State private var limitSheet: MachineLimitItem?
    #if DEBUG
    @State private var limitShotOpened = false
    @State private var debugSectionRead = false
    #endif
    private var unmonitored: Bool { !unmonitoredGroups.isEmpty && unmonitoredGroups.count >= model.groupIDs.count }

    init(settingsScope: Bool = false, initialSection: ResourcesSection? = nil) {
        self.settingsScope = settingsScope
        self.initialSection = initialSection
        _section = State(initialValue: initialSection ?? (settingsScope ? .computers : .tokens))
    }

    var body: some View {
        // Behind another section (the Mac keeps the page, `MacPageStack`): as they are now, not followed push by push.
        // The current assistant's computers, where the hub has several assistants; Settings lists its own scope's.
        let machines = settingsScope ? settingsMachines : model.scopedMachines(inFront: inFront)
        let agents = MachineDetailView.agentsByMachine(model, inFront: inFront)
        let tallies = Dictionary(machines.map { ($0.ref, AgentTally(agents[$0.ref] ?? [])) }, uniquingKeysWith: { a, _ in a })
        let alerts = Dictionary(machines.map { ($0.ref, alertLevel($0)) }, uniquingKeysWith: { a, _ in a })
        let fleet = ResourcesFleetSummary.compute(machines.map { m in
            ResourcesFleetMachine(id: m.ref.path, name: m.name, online: m.online,
                                  cores: m.system?.cores, memory: m.system?.memory, metrics: metrics[m.ref])
        })
        let usageCards = machines.compactMap { metrics[$0.ref]?.usage }

        let today = ResourcesTodaySummary.compute(hours: tokenUsage.hours, cards: usageCards)
        let curve = tokenUsage.hours.map { ResourcesTodayCurve.build(hours: $0, used: today.used) }

        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                #if DEBUG
                // Simulator screenshots of the usage cards (#13173): the cards first, not below every computer.
                if ProcessInfo.processInfo.arguments.contains("-showUsageCardsDemo") { UsageWindowsCard() }
                #endif

                ResourcesSummaryTiles(today: today, sparkline: curve?.sparkline() ?? [], fleet: fleet, section: section,
                                      onSelect: { section = $0 })

                SegmentedChoice(String(localized: "resources.sections", defaultValue: "Section", comment: "Resources page: the segmented control's spoken name"),
                                [(value: ResourcesSection.tokens, label: String(localized: "Usage")), // no "token" in beginner copy (#23679)
                                 (value: .computers, label: String(localized: "Computers")),
                                 (value: .quotas, label: String(localized: "resources.segment.quotas", defaultValue: "Quotas", comment: "Resources segment: subscription quotas"))],
                                selection: $section)
                    .accessibilityIdentifier("resources.sections")
                    .padding(.top, Theme.Space.xs)

                switch section {
                case .tokens:
                    VStack(alignment: .leading, spacing: Theme.Space.l) {
                        ResourcesTodayCard(summary: today, curve: curve)
                        TokenUsageContent(usage: tokenUsage, projectRange: $projectRange,
                                          pickedDay: $pickedDay, pickedHour: $pickedHour)
                    }
                    .accessibilityIdentifier("resources.section.tokens")
                case .computers:
                    computersSection(machines, tallies: tallies, alerts: alerts)
                        .accessibilityIdentifier("resources.section.computers")
                case .quotas:
                    #if DEBUG
                    if !ProcessInfo.processInfo.arguments.contains("-showUsageCardsDemo") {
                        ResourcesQuotasSection().accessibilityIdentifier("resources.section.quotas")
                    }
                    #else
                    ResourcesQuotasSection().accessibilityIdentifier("resources.section.quotas")
                    #endif
                }
            }
            .padding(Theme.Space.l)
        }
        #if DEBUG
        // `-openMachinesFootnote YES`: the page opens at its foot, where it says what load counts (screenshots, #12519).
        .defaultScrollAnchor(UserDefaults.standard.bool(forKey: "openMachinesFootnote") ? .bottom : nil)
        .onAppear {
            // `-openResourcesSection tokens|computers|quotas` (screenshots), read once: coming back from a computer
            // keeps the section chosen since. The footnote's shot is on Computers.
            guard !debugSectionRead else { return }
            debugSectionRead = true
            let d = UserDefaults.standard
            if let raw = d.string(forKey: "openResourcesSection"), let s = ResourcesSection(rawValue: raw) { section = s }
            else if d.bool(forKey: "openMachinesFootnote") { section = .computers }
        }
        #endif
        .themedGroupedPage()
        .navigationDestination(item: $usageMap) { UsageMapView(route: $0) }
        .sheet(item: $limitSheet) { item in
            let mm = metrics[item.ref]
            MachineLimitSheet(machineName: item.name, alert: item.live(mm, cores: (mm?.system ?? model.machine(item.ref)?.system)?.cores))
        }
        .navigationTitle(String(localized: "Resources"))
        // Large wherever it is pushed (the Agents list's stack would make it inline, and the principal item below would
        // then hide the title); the bar's middle is only for Connecting… and the like.
        .navigationBarTitleDisplayMode(.large)
        .pageToolbar {
            ToolbarItem(placement: .principal) { ConnectionTitle() }
            if model.canAddComputer {
                ToolbarItem(placement: .primaryAction) {
                    Button { adding = .add } label: { Label("Add Computer", systemImage: Theme.Icon.add) }
                        .help("Add Computer")
                        .accessibilityIdentifier("machines.add")
                }
            }
        }
        .addComputerSheet($adding)
        .task {
            if settingsScope {
                settingsContext = AssistantSettingsRequestScope(model)
                updateSettingsMachines()
            }
        }
        .onChange(of: model.machines) { if settingsScope { updateSettingsMachines() } }
        .onChange(of: model.managerRoster) { if settingsScope { updateSettingsMachines() } }
        .refreshable {
            // The requests hit different endpoints and write separate state, so start them together: one slow
            // hub must not keep the others waiting (nor the refresh spinner).
            async let refreshed: Void = model.refresh()
            async let metricsLoaded: Void = loadMetrics()
            async let usageLoaded: Void = UsageWindowsStore.shared.load(model)
            async let tokensLoaded: Void = tokenUsage.loadAll()
            await refreshed
            await metricsLoaded
            await usageLoaded
            await tokensLoaded
        }
        .tabActiveTask(id: phase == .active) {
            guard phase == .active else { return } // in the background or another tab: nothing to draw, nothing to fetch
            while !Task.isCancelled {
                await loadMetrics()
                #if DEBUG
                openLimitForShots()
                #endif
                try? await Task.sleep(for: .seconds(10))
            }
        }
        .tabActiveTask(id: phase == .active ? "usage" : "") {
            guard phase == .active else { return }
            await UsageWindowsStore.shared.poll(model)
        }
        .tabActiveTask(id: phase == .active ? "tokens" : "") {
            guard phase == .active else { return }
            await tokenUsage.loadAll()
            await tokenUsage.pollHours()
        }
    }

    /// The Computers section: how many are online and what needs a look, then the cards (most pressing first), each
    /// opening its computer; or how to add the first one.
    @ViewBuilder
    private func computersSection(_ machines: [Machine], tallies: [MachineRef: AgentTally], alerts: [MachineRef: MetricLevel]) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            if !machines.isEmpty {
                let activeAlerts = alerts.values.filter { $0 > .normal }
                let waiting = tallies.values.reduce(0) { $0 + $1.needsYou }
                summary(machines, alerts: activeAlerts, waiting: waiting)
            }
            if model.isMultiHub {
                // Several groups of hubs: one block each, under its name (docs/protocol/multi-hub.md).
                ForEach(model.groupIDs, id: \.self) { g in
                    let mine = machines.filter { $0.group == g }
                    if !mine.isEmpty {
                        groupHeader(g, machines: mine)
                        grid(mine, tallies: tallies, alerts: alerts)
                    }
                }
            } else {
                grid(machines, tallies: tallies, alerts: alerts)
            }
            if machines.isEmpty, model.canAddComputer {
                EmptyStateView(symbol: Theme.Icon.machines, title: String(localized: "No computers yet"),
                               message: String(localized: "Add one and Persona can work on it for you."),
                               action: (String(localized: "Add Computer"), { adding = .add }))
            } else if machines.isEmpty {
                // A hub without machines_add: computers are added in its admin page, as before.
                EmptyStateView(symbol: Theme.Icon.machines, title: String(localized: "No machines yet"), message: String(localized: "Once the hub is connected, the hub machine and the computers it connects to appear here."))
            } else if !unmonitored {
                // What load counts, under the cards that show it (#12519): the number alone read as a wrong one.
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text("CPU, memory and network update every 10 seconds. Charts show the last hour.")
                    Text(MachineCard.loadDefinition)
                }
                .font(Theme.Font.label).foregroundStyle(.secondary)
                .padding(.horizontal, Theme.Space.xs)
                .accessibilityIdentifier("machines.footnote")
            }
        }
    }

    private func updateSettingsMachines() {
        guard var context = settingsContext else { return }
        if context.group == model.hub?.group { context.roster = model.managerRoster }
        settingsMachines = context.machines(model.machines)
    }

    /// The cards, what needs a look first.
    private func grid(_ machines: [Machine], tallies: [MachineRef: AgentTally], alerts: [MachineRef: MetricLevel]) -> some View {
        let ordered = MachineConcern.ordered(machines) { m in
            MachineConcern.of(m, alert: alerts[m.ref] ?? .normal, waiting: tallies[m.ref]?.needsYou ?? 0)
        }
        // The cards of a row are as tall as its tallest (`fillsRow`): a card with more alert chips or a two-line
        // subtitle left its neighbours short and their charts at another height (#905).
        return LazyVGrid(columns: [GridItem(.adaptive(minimum: Theme.Size.cardColumn), spacing: Theme.Space.m, alignment: .top)],
                         spacing: Theme.Space.m) {
            ForEach(ordered, id: \.ref) { m in
                NavigationLink(value: MachineDetailRoute(m.ref)) {
                    MachineCard(machine: m, tally: tallies[m.ref], metrics: metrics[m.ref], showsMetrics: !unmonitoredGroups.contains(m.group),
                                fillsRow: true, onUsageMap: { usageMap = $0 },
                                onLimit: { limitSheet = MachineLimitItem(ref: m.ref, name: m.name, alert: $0) })
                }
                .buttonStyle(.plain)
            }
        }
        .animation(Theme.Motion.layout, value: ordered.map(\.ref))
    }

    /// A group's name over its cards, with how its link is and how many of its machines are online.
    private func groupHeader(_ group: String, machines: [Machine]) -> some View {
        HStack(spacing: Theme.Space.sm) {
            if let live = model.socket(group) { HubStatusDot(live: live) }
            Text(model.groupName(group)).font(Theme.Font.sectionHeader).foregroundStyle(.secondary).lineLimit(1)
            Text("\(machines.filter(\.online).count)/\(machines.count)").font(Theme.Font.label).foregroundStyle(.tertiary)
            Spacer(minLength: 0)
        }
        .padding(.horizontal, Theme.Space.xs)
        .padding(.top, Theme.Space.s)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("machines.group.\(group)")
    }

    #if DEBUG
    /// `-openMachineLimit processes|open_files`: the first computer's limit sheet of that kind, once its numbers have come
    /// (screenshots, #20496; the mock's `MOCK_MACHINE_PROBLEMS=1`).
    private func openLimitForShots() {
        guard !limitShotOpened, let want = UserDefaults.standard.string(forKey: "openMachineLimit") else { return }
        let kind: MetricAlert.Kind = want == "open_files" ? .openFiles : .processes
        for m in model.machines where m.online {
            guard let mm = metrics[m.ref], let s = mm.latest,
                  let a = MetricAlert.of(s, cores: (mm.system ?? m.system)?.cores).first(where: { $0.kind == kind }) else { continue }
            limitShotOpened = true
            limitSheet = MachineLimitItem(ref: m.ref, name: m.name, alert: a)
            return
        }
    }
    #endif

    /// The worst of a machine's latest values; normal while it is offline or has sent nothing lately.
    private func alertLevel(_ m: Machine) -> MetricLevel {
        guard m.online, let mm = metrics[m.ref], let s = mm.latest else { return .normal }
        return MetricAlert.of(s, cores: (mm.system ?? m.system)?.cores).first?.level ?? .normal
    }

    private func summary(_ machines: [Machine], alerts: [MetricLevel], waiting: Int) -> some View {
        let online = machines.filter(\.online).count
        // Wraps to a second line rather than cutting the last one off (Japanese did: #5648).
        return LarkFlowLayout(spacing: Theme.Space.l, lineSpacing: Theme.Space.xs) {
            Label("\(online)/\(machines.count) online", systemImage: Theme.Icon.dot)
                .labelStyle(DotLabel(color: online == machines.count ? Theme.positive : .secondary))
            if let worst = alerts.max() {
                HStack(spacing: Theme.Space.xs) {
                    ThemedIcon(Theme.Icon.errorFilled).foregroundStyle(MetricColor.level(worst))
                    // Machines with any alert, CPU, memory, disk or load, so it says "high readings", never "load" (#12519).
                    Text("\(alerts.count) machines running high")
                }
            }
            if waiting > 0 {
                Label("\(waiting) agents need you", systemImage: Theme.Icon.dot)
                    .labelStyle(DotLabel(color: StatusPalette.needsYou.dot))
            }
        }
        .font(Theme.Font.captionMedium)
        .lineLimit(1)
        .minimumScaleFactor(0.8)
        .padding(.horizontal, Theme.Space.xs)
    }

    /// Every group's metrics (each hub keeps its own machines').
    private func loadMetrics() async {
        // Every group at once, and only those whose link is up: a hub out of reach held the others' numbers back by its
        // requests' 30 s every round (#4705). One that is not asked keeps its last numbers.
        let context = settingsContext ?? AssistantSettingsRequestScope(model)
        let groups = settingsScope ? [context.group] : model.groupIDs
        let apis = Dictionary(groups.compactMap { g in model.api(g).map { (g, $0) } }, uniquingKeysWith: { a, _ in a })
        let connected = Set(groups.filter { model.socket($0)?.looksConnected == true })
        // A roster restored from the last launch can group the page, but cannot name a manager until this launch reads it.
        let rosters = model.managerRosters.filter { !model.rostersKept.contains($0.key) }
        await metricsLoader.load(groups, rosters: rosters, apis: apis, connected: connected,
                                 settings: settingsScope ? context : nil)
    }

}

struct DotLabel: LabelStyle {
    var color: Color
    func makeBody(configuration: Configuration) -> some View {
        HStack(spacing: Theme.Space.sm) {
            Circle().fill(color).scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
            configuration.title
        }
    }
}

/// One machine: on Machines with its numbers, and at the top of its page without them (the page has the charts).
struct MachineCard: View {
    @Environment(AppModel.self) private var model
    var machine: Machine
    /// Its agents counted; nil counts them here.
    var tally: AgentTally?
    /// Its latest values (and for Machines the last hour); nil until they come, or from a hub without machine monitoring.
    var metrics: MachineMetrics?
    var showsMetrics = true
    /// Off at the top of its own page, whose title is the name already.
    var showsName = true
    /// In Machines' grid: as tall as the row, an online card's counts and charts at the bottom so they line up across it
    /// (an offline card keeps its words at the top). At the top of a machine's page it is as tall as its content.
    var fillsRow = false
    /// Opens the disk usage map from the Disk almost full chip when the card itself is a link (Machines' grid).
    var onUsageMap: ((MachineUsageMapRoute) -> Void)?
    /// Opens the limit sheet from a Too many processes / Too many open files chip (#20496); nil leaves the chip as it is.
    var onLimit: ((MetricAlert) -> Void)?

    var body: some View {
        let system = machine.system ?? metrics?.system
        let sample = machine.online ? metrics?.latest : nil
        let alerts = sample.map { MetricAlert.of($0, cores: system?.cores) } ?? []
        let worst = alerts.first?.level ?? .normal
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                HStack(spacing: Theme.Space.m) {
                    OSBadge(system: system, fallback: machine.symbol, size: Theme.Size.avatarM, online: machine.online)
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        // Color.primary / Color.secondary, not .primary / .secondary: the hierarchical styles come out a step
                        // lighter where the card sits in a section header.
                        if showsName {
                            Text(machine.name).font(Theme.Font.heading).foregroundStyle(Color.primary).lineLimit(1)
                        }
                        // One line: "4 cores" no longer breaks in the middle on a narrow card.
                        Text(Self.subtitle(machine, system: system)).font(Theme.Font.label).foregroundStyle(Color.secondary).lineLimit(1)
                    }
                    Spacer(minLength: Theme.Space.sm)
                    status
                }
                if !alerts.isEmpty {
                    FlowLayoutRow {
                        ForEach(alerts, id: \.label) { a in
                            if a.kind == .disk, machine.online {
                                // Disk almost full opens what is using the space (#14576), the biggest reclaimable marked.
                                MachineUsageMapLink(route: MachineUsageMapRoute(ref: machine.ref, reclaim: true), open: onUsageMap) { AlertChip(alert: a) }
                                    .buttonStyle(.plain)
                                    .accessibilityHint(String(localized: "Shows what's using the space"))
                                    .accessibilityIdentifier("machine.alert.disk.\(machine.id)")
                            } else if Self.opensLimitSheet(a), let onLimit {
                                // Too many processes / open files say why and what to do (#20496).
                                Button { onLimit(a) } label: { AlertChip(alert: a).tapTargetOutset() }
                                    .buttonStyle(.plain)
                                    .accessibilityHint(String(localized: "Shows why and what to do"))
                                    .accessibilityIdentifier("machine.alert.\(a.kind == .openFiles ? "open_files" : "processes").\(machine.id)")
                            } else {
                                AlertChip(alert: a)
                            }
                        }
                    }
                }
            }
            .frame(maxHeight: fillsRow && machine.online ? .infinity : nil, alignment: .top)
            if machine.online {
                VStack(alignment: .leading, spacing: Theme.Space.m) {
                    AgentCounts(tally: tally ?? AgentTally(MachineDetailView.agents(model, machine.ref)))
                    if showsMetrics { metricsRow(sample) }
                }
                // Sized before the stretching part above: second in line, the values (which may shrink to fit) came
                // out smaller than in a card of their own.
                .layoutPriority(1)
            } else if let manager = model.offlineManager(of: machine, group: machine.group) {
                // Offline with its manager on a hub with several (#1919): the hub's words would blame the computer.
                Text("Its assistant “\(manager.name)” is offline. It comes back online once the assistant is back.")
                    .font(Theme.Font.label).foregroundStyle(Color.secondary).lineLimit(3)
                    .accessibilityIdentifier("machine.managerOffline")
            } else if let lines = AddComputerText.machineLines(machine) {
                // A known error_code in words (docs/assistant/onboarding.md 5.3), or the hub's error read in plain words with
                // the raw one under it; the whole of it is on its page (Details).
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    // Three lines for why and what to do (English and Japanese need them for the step); a raw error keeps two.
                    Text(lines.line).font(Theme.Font.label).foregroundStyle(Color.secondary).lineLimit(lines.detail == nil ? 2 : 3)
                    if let detail = lines.detail {
                        Text(detail).font(Theme.Font.caption).foregroundStyle(.tertiary).lineLimit(1)
                    }
                }
            }
            if machine.isPending, model.canConfirmComputer(machine.group) {
                PendingRow(machine: machine)
            }
            if machine.nodeMismatch == true || machine.deploying == true {
                DeployRow(machine: machine)
            }
        }
        .frame(maxHeight: fillsRow ? .infinity : nil, alignment: .top)
        .card(padding: 14)
        .overlay {
            if worst > .normal {
                RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                    .stroke(MetricColor.level(worst).opacity(0.7), lineWidth: Theme.Size.lineMedium)
            }
        }
        .contentShape(.rect)
        // VoiceOver reads the card as one link, so the Disk almost full chip inside it is also an action of the card.
        .accessibilityActions {
            if let onUsageMap, machine.online, alerts.contains(where: { $0.kind == .disk }) {
                Button(String(localized: "See What's Using Space")) {
                    onUsageMap(MachineUsageMapRoute(ref: machine.ref, reclaim: true))
                }
            }
            if let onLimit {
                ForEach(alerts.filter(Self.opensLimitSheet), id: \.label) { a in
                    Button(a.label) { onLimit(a) }
                }
            }
        }
    }

    /// The chips that open the limit sheet: the node's processes and open files near their limit (#20496).
    static func opensLimitSheet(_ a: MetricAlert) -> Bool { a.kind == .processes || a.kind == .openFiles }

    /// What load counts, in one sentence wherever load is shown: the footnote of Machines and of a machine's charts
    /// (docs/server/machines.md, "What load counts"; the web's `lib-machine-alerts.load_definition`).
    static var loadDefinition: String {
        String(localized: "Load is the number of threads running or waiting for a CPU, averaged over a minute (Linux also counts threads waiting for the disk). It isn't a percentage: above 1 per core, some threads are waiting. On a Mac, work at background priority may run on only some of the cores, so threads can wait while CPU stays low.")
    }

    /// The line under CPU: load per core ("Load 1.4 per core"), the figure the alerts go by; the raw load average
    /// ("Load 25.4") only while the core count is unknown.
    static func loadLine(_ s: MetricSample?, cores: Int?) -> String? {
        guard let load = s?.load else { return nil }
        if let perCore = MetricFormat.loadPerCore(load, cores: cores) {
            return String(localized: "Load \(MetricFormat.perCore(perCore)) per core")
        }
        return String(localized: "Load \(MetricFormat.load(load))")
    }

    /// "Ubuntu 24.04.1 LTS · 16 cores · 64.0 GB"; the host name when the machine never said what it runs.
    static func subtitle(_ m: Machine, system: MachineSystem?) -> String {
        guard let sys = system else { return m.hostname ?? m.sshHost ?? m.id }
        var parts = [sys.name]
        if sys.cores > 0 { parts.append(String(localized: "\(sys.cores) cores")) }
        if sys.memory > 0 { parts.append(MetricFormat.bytes(sys.memory)) }
        return parts.joined(separator: " · ")
    }

    @ViewBuilder private var status: some View {
        if machine.isPending {
            Text("Waiting for you [Chat View 99e510]").font(Theme.Font.labelStrong).foregroundStyle(Theme.cautionText).lineLimit(1).fixedSize()
                .accessibilityIdentifier("machine.pending")
        } else if machine.neverConnected {
            Text("Not connected yet").font(Theme.Font.labelStrong).foregroundStyle(Color.secondary).lineLimit(1).fixedSize()
        } else if machine.online {
            HStack(spacing: Theme.Space.sm) {
                Circle().fill(Theme.positive).scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                Text("Online").font(Theme.Font.labelStrong).foregroundStyle(Theme.positive)
            }
            .fixedSize()
        } else {
            VStack(alignment: .trailing, spacing: Theme.Space.xxs) {
                Text("Offline [Machine Entity be1b4f]").font(Theme.Font.labelStrong).foregroundStyle(Color.secondary)
                if let seen = model.lastSeen(machine.ref) ?? machine.lastSeen, seen.timeIntervalSince1970 > 0 {
                    Text(WhenText.text(of: seen)).font(Theme.Font.label).foregroundStyle(.tertiary)
                }
            }
            .fixedSize()
        }
    }

    /// Four columns while every value fits its share whole, two by two when one does not.
    private func metricsRow(_ s: MetricSample?) -> some View {
        EqualColumns { metricCells(s) }
            .accessibilityElement(children: .combine)
    }

    @ViewBuilder private func metricCells(_ s: MetricSample?) -> some View {
        let points = metrics?.points ?? []
        let end = Date.now
        let domain = end.addingTimeInterval(-3600)...end
        MetricCell(title: "CPU", value: MetricFormat.percent(s?.cpu), detail: Self.loadLine(s, cores: (machine.system ?? metrics?.system)?.cores),
                   level: MetricLevel.of(s?.cpu, warn: 75, crit: 90)) {
            Sparkline(points: points, series: [ChartSeries(name: "CPU", color: MetricColor.cpu) { $0.cpu }], domain: domain, yMax: 100)
        }
        MetricCell(title: String(localized: "Memory [Machine Detail View 7d8f8c]"), value: MetricFormat.percent(s?.memPercent),
                   detail: s.map { MetricFormat.bytes($0.memUsed) + " / " + MetricFormat.bytes($0.memTotal) },
                   level: MetricLevel.of(s?.memPercent, warn: 80, crit: 90)) {
            let total = Double(s?.memTotal ?? metrics?.system?.memory ?? 0)
            Sparkline(points: points, series: [ChartSeries(name: String(localized: "Memory [Machine Detail View 7d8f8c]"), color: MetricColor.mem) { p in
                p.mem.map { total > 0 ? 100 * $0 / total : 0 }
            }], domain: domain, yMax: 100)
        }
        MetricCell(title: String(localized: "Network"), value: s == nil ? "—" : "↓ " + MetricFormat.rate(s?.netRx),
                   detail: s == nil ? nil : "↑ " + MetricFormat.rate(s?.netTx), level: .normal) {
            Sparkline(points: points, series: [
                ChartSeries(name: String(localized: "Down"), color: MetricColor.rx) { $0.rx },
                ChartSeries(name: String(localized: "Up"), color: MetricColor.tx) { $0.tx },
            ], domain: domain, yMax: nil)
        }
        if let usage = metrics?.usage {
            MetricCell(title: String(localized: "Tokens"), value: TokenFormat.perMinute(usage.perMinute),
                       detail: String(localized: "Today \(TokenFormat.count(usage.today.total))"), level: .normal) {
                let (minutes, value) = Self.usageSparkline(usage, now: end)
                Sparkline(points: minutes, series: [ChartSeries(name: String(localized: "Tokens"), color: UsageColor.total) { value[$0.t] }],
                          domain: domain, yMax: nil)
            }
        }
    }

    /// The last hour of all tokens by minute as points for a sparkline, and each minute's value.
    static func usageSparkline(_ usage: UsageCard, now: Date) -> ([MetricPoint], [Int64: Double]) {
        let minute = Int64(now.timeIntervalSince1970) / 60 * 60
        var values: [Int64: Double] = [:]
        let points = usage.recent.enumerated().map { i, n in
            let t = minute - Int64(usage.recent.count - 1 - i) * 60
            values[t] = Double(n)
            return MetricPoint(t: t)
        }
        return (points, values)
    }
}

/// Needs You / Working / Idle side by side, a dot and a count each; a state with none stays gray.
struct AgentCounts: View {
    var tally: AgentTally

    var body: some View {
        // Side by side in equal shares; one under another when a word does not fit its share.
        EqualColumns(spacing: Theme.Space.s, rowSpacing: Theme.Space.xs, fallbackColumns: 1) {
            item(tally.needsYou, StateName.needsYou.text, tone: StatusPalette.needsYou, ink: StatusPalette.needsYou.text)
            item(tally.working, StateName.working.text, tone: StatusPalette.working, ink: StatusPalette.working.text)
            item(tally.idle, String(localized: "Idle"), tone: StatusPalette.idle, ink: Color.primary)
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .background(Color.primary.opacity(0.04), in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }

    private func item(_ n: Int, _ label: String, tone: StatusTone, ink: Color) -> some View {
        HStack(spacing: Theme.Space.sm) {
            Circle().fill(n > 0 ? tone.dot : StatusPalette.offline.dot).scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
            Text("\(n)").font(Theme.Font.bodyStrong.monospacedDigit()).foregroundStyle(n > 0 ? ink : Color.secondary)
                .contentTransition(.numericText(value: Double(n)))
            Text(label).font(Theme.Font.label).foregroundStyle(Color.secondary).lineLimit(1).fixedSize()
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(n) agents \(label)")
    }
}

/// CPU / Memory / Network on a card: the value now, a detail under it, the last hour under that.
struct MetricCell<Chart: View>: View {
    var title: String
    var value: String
    var detail: String?
    var level: MetricLevel
    @ViewBuilder var chart: Chart

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.xs) {
                Text(title).font(Theme.Font.label).foregroundStyle(Color.secondary).lineLimit(1).minimumScaleFactor(0.6)
                if level > .normal {
                    ThemedIcon(Theme.Icon.errorFilled).font(Theme.Font.label).imageScale(.small).foregroundStyle(MetricColor.level(level))
                }
            }
            Text(value).font(Theme.Font.bodyStrong.monospacedDigit()).foregroundStyle(Color.primary).lineLimit(1).minimumScaleFactor(0.7)
            Text(detail ?? " ").font(Theme.Font.label.monospacedDigit()).foregroundStyle(Color.secondary).lineLimit(1).minimumScaleFactor(0.7)
            chart.scaledFrame(height: Theme.Size.wellS).padding(.top, Theme.Space.xxs)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .equalColumnShrink(0.7)
    }
}

/// What is too high: the icon carries the level's color, the words stay in text ink (warning yellow is unreadable
/// as text on a light card).
struct AlertChip: View {
    var alert: MetricAlert

    var body: some View {
        let color = MetricColor.level(alert.level)
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(alert.level == .critical ? Theme.Icon.critical : Theme.Icon.errorFilled)
                .foregroundStyle(color)
            Text(alert.label).foregroundStyle(Color.primary)
        }
        .font(Theme.Font.labelStrong)
        .lineLimit(1)
        // A problem's chip says how much ("Too many processes · 2,666 of 2,666"): smaller rather than cut at the largest
        // text sizes (#20496).
        .minimumScaleFactor(0.7)
        .padding(.horizontal, Theme.Space.s)
        .padding(.vertical, Theme.Space.xs)
        .background(color.opacity(0.16), in: .capsule)
        .accessibilityLabel(alert.level == .critical ? String(localized: "Critical: \(alert.label)") : String(localized: "Warning: \(alert.label)"))
    }
}

/// A machine whose personad is not the hub's build: says so, and Redeploy has the hub install its own build there.
struct DeployRow: View {
    @Environment(AppModel.self) private var model
    var machine: Machine
    @State private var starting = false

    var body: some View {
        let busy = machine.deploying == true || starting
        let canDeploy = NodeHealth.canDeploy(machine)
        HStack(spacing: Theme.Space.m) {
            Label(text(busy), systemImage: busy ? Theme.Icon.retry : Theme.Icon.errorFilled)
                .font(Theme.Font.label)
                .foregroundStyle(Theme.cautionText)
                .frame(maxWidth: .infinity, alignment: .leading)
            Button { Task { await deploy() } } label: {
                if busy {
                    ProgressView().controlSize(.small)
                } else {
                    Text("Redeploy").font(Theme.Font.labelStrong).lineLimit(1)
                }
            }
            .themedButton()
            .disabled(busy || !canDeploy)
            .accessibilityLabel(busy ? String(localized: "Deploying") : String(localized: "Redeploy"))
        }
    }

    private func text(_ busy: Bool) -> String {
        if busy {
            if machine.deploying == true, let phase = MachineDeployPhase.of(machine) { return phase.message }
            return String(localized: "Installing the hub's Persona build on this computer…")
        }
        if !NodeHealth.canDeploy(machine), let reason = NodeHealth.deployReason(machine) { return reason }
        if let e = machine.deployError, !e.isEmpty { return String(localized: "Last deploy failed: \(e)") }
        return String(localized: "Persona on this computer isn't from the same deploy as the hub")
    }

    /// Deploys `machine` through its owning hub group's API client rather than the default hub (#22225).
    @discardableResult
    static func deploy(_ machine: Machine, in model: AppModel) async throws -> Bool {
        guard let api = model.api(machine.group) else { return false }
        try await api.deploy(machine: machine.id)
        return true
    }

    private func deploy() async {
        guard model.api(machine.group) != nil else { return }
        starting = true
        defer { starting = false }
        do {
            guard try await Self.deploy(machine, in: model) else { return }
            Haptics.tap()
            await model.refresh()
        } catch {
            if let m = error.shown { model.toast = Toast(String(localized: "Deploy failed: \(m)"), style: .error) }
        }
    }
}

/// A computer waiting for the user (feature machine_trust): It's Mine / Not Mine once it is online (it can be looked at),
/// Remove while it is not. Not Mine and Remove sit apart from It's Mine, quieter, and ask first (HIG-058, #18014): the hub
/// forgets the computer and its credentials, so it has to be added again.
struct PendingRow: View {
    @Environment(AppModel.self) private var model
    var machine: Machine
    @State private var busy = false
    @State private var confirmingReject = false

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            if machine.online {
                Button { Task { await run(confirm: true) } } label: { Text("It's Mine").font(Theme.Font.labelStrong).lineLimit(1) }
                    .themedButton(prominent: true)
                    .accessibilityIdentifier("machine.confirm")
            }
            if busy { ProgressView().controlSize(.small) }
            Spacer(minLength: Theme.Space.l)
            Button(role: .destructive) { confirmingReject = true } label: {
                Text(rejectTitle).font(Theme.Font.labelStrong).lineLimit(1).tapTargetHeight()
            }
            .buttonStyle(.borderless)
            .accessibilityIdentifier("machine.reject")
        }
        .disabled(busy)
        .accessibleConfirmationDialog(machine.online ? String(localized: "Not your computer?") : String(localized: "Remove this computer?"),
                                      isPresented: $confirmingReject, titleVisibility: .visible, hasCancel: true) {
            Button(rejectTitle, role: .destructive) { Task { await run(confirm: false) } }
                .accessibilityIdentifier("machine.reject.confirm")
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("“\(machine.name)” is removed from your computers and can't connect until it is added again.")
        }
    }

    /// Not Mine while it is online, Remove while it is not.
    private var rejectTitle: String {
        machine.online ? String(localized: "Not Mine") : String(localized: "Remove [Add Computer View c94330]")
    }

    private func run(confirm: Bool) async {
        guard let api = model.api(machine.group) else { return }
        busy = true
        defer { busy = false }
        do {
            if confirm { try await api.confirmMachine(machine.id) } else { try await api.rejectMachine(machine.id) }
            confirm ? Haptics.success() : Haptics.tap()
            model.toast = Toast(confirm ? String(localized: "Added: \(machine.name)") : String(localized: "Removed “\(machine.name)”"), style: .success)
            await model.refresh()
        } catch {
            model.toast = Toast(AddComputerText.failure(error).message, style: .error)
            await model.refresh()
        }
    }
}
