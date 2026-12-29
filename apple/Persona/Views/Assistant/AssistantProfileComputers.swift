#if os(iOS)
import PersonaModuleAPI
import SwiftUI

struct AssistantProfileComputers: View {
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase
    @Environment(\.tabIsActive) private var inFront

    private var machines: [Machine] { AssistantSettingsRequestScope(model).machines(model).filter { !$0.isPending } }

    var body: some View {
        let computers = machines
        let connected = model.live.looksConnected
        let capability = model.liveScreen
        let primary = computers.first { $0.id == model.assistantConfig?.machineID }
        let ready = computers.filter { connected && $0.online && capability?.canShow($0.ref) == true }
        let target = ready.first { $0.ref == primary?.ref } ?? ready.first
        let highlighted = target ?? primary ?? computers.first
        return VStack(alignment: .leading, spacing: Theme.Space.m) {
            AssistantProfileHeading("Computers & Live Screen")
            screenCard(target: target, fallback: highlighted, connected: connected, capability: capability)
            computerRows(computers, highlighted: highlighted?.ref)
            if AssistantMigrationPlacement.move.shows(in: model.hub?.uiPlacementProjection(in: AssistantMigrationPlacement.region.id)) {
                AssistantProfileLink(route: .assistantMigration, title: "Move to another computer", symbol: Theme.Icon.machines)
                    .accessibilityIdentifier("assistant-migration-open")
            }
            runtimeDetails
        }
    }

    private func screenCard(target: Machine?, fallback: Machine?, connected: Bool, capability: (any LiveScreen)?) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            if let capability, let target {
                availableScreen(target, using: capability)
            } else {
                unavailableScreen(connected: connected, computer: fallback)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .card(padding: Theme.Space.m, radius: Theme.Radius.bubble)
    }

    private func availableScreen(_ computer: Machine, using screen: any LiveScreen) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            machineStatus(computer)
            if phase == .active, inFront, !screen.isOpen, screen.smallWindow == nil {
                screen.preview(computer.ref)
                    .id(computer.ref)
            }
            Button {
                screen.open(computer.ref, unlock: false)
            } label: {
                HStack(spacing: Theme.Space.s) {
                    Text("Open Screen").lineLimit(1)
                    ThemedIcon(Theme.Icon.open)
                }
                .font(Theme.Font.bodyStrong)
                .frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .accessibilityIdentifier("assistant-profile-open-screen")
        }
    }

    private func unavailableScreen(connected: Bool, computer: Machine?) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let computer { machineStatus(computer) }
            Label {
                Text(connected ? String(localized: "Screen sharing is unavailable") : String(localized: "Can't reach the hub"))
                    .font(Theme.Font.secondary)
            } icon: {
                ThemedIcon(connected ? Theme.Icon.screen : Theme.Icon.offline)
            }
            .foregroundStyle(.secondary)
            .accessibilityIdentifier("assistant-profile-screen-unavailable")
        }
    }

    private func computerRows(_ computers: [Machine], highlighted: MachineRef?) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            AssistantProfileLink(route: .computers, title: "Computers", symbol: Theme.Icon.machines,
                                 detail: computers.isEmpty ? String(localized: "No computers connected") : nil)
                .accessibilityIdentifier("assistant-profile-computer-settings")
            ForEach(computers.filter { $0.ref != highlighted }.prefix(3), id: \.ref) { computer in
                Divider()
                machineStatus(computer)
            }
        }
        .card(padding: Theme.Space.m)
    }

    private func machineStatus(_ computer: Machine) -> some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(computer.symbol).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
            Text(computer.name).font(Theme.Font.heading)
            Spacer(minLength: Theme.Space.xs)
            AssistantProfileOnlineBadge(online: computer.online && model.live.looksConnected)
        }
        .accessibilityElement(children: .combine)
    }

    @ViewBuilder private var runtimeDetails: some View {
        if let state = model.assistantConfig, let computer = model.machine(model.hubRef(state.machineID)) {
            // A header that names its section: the shared fold's header and chevron (3.10.1, #23900), one card around it.
            VStack(alignment: .leading, spacing: Theme.Space.flush) {
                DisclosureSection {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        LabeledContent {
                            Text(computer.name)
                        } label: {
                            Text("Runs On")
                        }
                        if !state.cwd.isEmpty {
                            LabeledContent {
                                Text(state.cwd).textSelection(.enabled)
                            } label: {
                                Text("Working Directory")
                            }
                        }
                    }
                    .padding(.top, Theme.Space.s)
                } label: {
                    Text("Runtime Details").font(Theme.Font.heading).foregroundStyle(.primary)
                }
            }
            .card(padding: Theme.Space.l)
        }
    }
}
#endif
