import PersonaWire
import SwiftUI

/// Routes `OverviewDestination` actions onto the active navigation path or sidebar place.
enum OverviewNavigation {
    @MainActor
    static func perform(_ destination: OverviewDestination, path: Binding<NavigationPath>, model: AppModel = .shared) {
        switch destination {
        case .computers:
            path.wrappedValue.append(MachineListRoute(section: .computers))
        case .machine(let ref):
            path.wrappedValue.append(MachineDetailRoute(ref))
        case .tokens:
            path.wrappedValue.append(MachineListRoute(section: .tokens))
        case .knowledge:
            #if os(iOS)
            model.showShellPage(.knowledge)
            #else
            path.wrappedValue.append(ShellRoute.knowledge)
            #endif
        case .calendar:
            #if os(iOS)
            // To-dos split (#24893): the day's calendar is Personal To-dos'
            if TodosSplit.isOn(features: model.hubFeatures) {
                return TodosSurfaceRequest.shared.openCalendar { model.showShellPage(.todos) }
            }
            TodoWorkspace.shared.open(TodoPlaceKind.today)
            model.showShellPage(.todos)
            #else
            path.wrappedValue.append(ShellRoute.todos)
            #endif
        case .todo(let id):
            #if os(iOS)
            // To-dos split (#24893): on its own side of the To-dos place
            if TodosSplit.openTodo(id, model: model) { return }
            #endif
            path.wrappedValue.append(TodoDetailRoute(id: id))
        case .routine:
            #if os(iOS)
            model.showShellPage(.routines)
            #else
            path.wrappedValue.append(ShellRoute.routines)
            #endif
        case .agent(let key):
            model.openLinked(key, item: nil)
        }
    }
}

/// iPhone and iPad Morning Overview page (#23301):
/// 2x2 tiles (Computers, Tokens, Knowledge base, Calendar), followed by Needs You and the Today timeline.
struct OverviewView: View {
    var onNavigate: @MainActor (OverviewDestination) -> Void

    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase
    @State private var overview = OverviewModel()

    private var activeTaskID: String {
        let group = model.hub?.group ?? ""
        let manager = model.assistantManagerID ?? ""
        return "\(phase == .active)|\(group)|\(manager)"
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("OverviewView")
        #endif
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.l) {
                if !overview.greetingText.isEmpty || !overview.dateText.isEmpty {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        if !overview.dateText.isEmpty {
                            Text(overview.dateText)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                        }
                        if !overview.greetingText.isEmpty {
                            Text(overview.greetingText)
                                .font(Theme.Font.title)
                                .foregroundStyle(Color.primary)
                                .lineLimit(1)
                        }
                    }
                    .padding(.horizontal, Theme.Space.xs)
                    .accessibilityElement(children: .combine)
                    .accessibilityIdentifier("overview.header")
                }

                // Two tiles a row, each row as tall as its taller tile's content (no fixed minimum, so a short tile never
                // leaves the row blank below both).
                VStack(spacing: Theme.Space.m) {
                    EqualColumns(spacing: Theme.Space.m) {
                        OverviewComputersTile(
                            snapshot: overview.computers,
                            onOpenComputers: { overview.open(.computers) },
                            onOpenMachine: { overview.open(.machine($0)) }
                        )
                        OverviewTokensTile(
                            snapshot: overview.tokens,
                            onOpenTokens: { overview.open(.tokens) }
                        )
                    }
                    EqualColumns(spacing: Theme.Space.m) {
                        OverviewKnowledgeTile(
                            snapshot: overview.knowledge,
                            onOpenKnowledge: { overview.open(.knowledge) }
                        )
                        OverviewCalendarTile(
                            snapshot: overview.calendarTile,
                            onOpenCalendar: { overview.open(.calendar) }
                        )
                    }
                }
                .accessibilityElement(children: .contain)
                .accessibilityIdentifier("overview.tiles")

                OverviewNeedsYouSection(
                    items: overview.needsYou,
                    onOpen: { overview.open($0) }
                )

                OverviewTodaySection(
                    snapshot: overview.today,
                    onOpen: { overview.open($0) }
                )
            }
            .padding(Theme.Space.page)
        }
        .themedGroupedPage()
        .navigationTitle(String(localized: "Overview [Sidebar]", defaultValue: "Overview", comment: "Navigation title for the morning overview page"))
        .navigationBarTitleDisplayMode(.large)
        .pageToolbar {
            ToolbarItem(placement: .principal) { ConnectionTitle() }
        }
        .refreshable {
            await overview.refresh(force: true)
        }
        .onAppear {
            overview.setNavigator(onNavigate)
        }
        .tabActiveTask(id: activeTaskID) {
            overview.setNavigator(onNavigate)
            guard phase == .active else { return }
            await overview.refresh()
            while !Task.isCancelled {
                try? await Task.sleep(for: .seconds(30))
                guard !Task.isCancelled else { break }
                await overview.tick()
            }
        }
        .onDisappear {
            overview.cancelAll()
        }
        .background {
            OverviewLiveWatcher(overview: overview)
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("overview.page")
    }
}

/// Narrow observer (P5) syncing live machine, interaction, and to-do updates into `OverviewModel` without redrawing `OverviewView`.
private struct OverviewLiveWatcher: View {
    @Environment(AppModel.self) private var model
    var overview: OverviewModel

    private var liveRevision: Int {
        var hasher = Hasher()
        hasher.combine(model.scopedMachines(inFront: true))
        hasher.combine(model.scopedInteractions)
        hasher.combine(TodoStore.shared.todos)
        return hasher.finalize()
    }

    var body: some View {
        Color.clear
            .frame(width: Theme.Size.nonvisualProbe, height: Theme.Size.nonvisualProbe)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
            .onChange(of: liveRevision) { _, _ in
                overview.syncLiveInputs()
            }
    }
}
