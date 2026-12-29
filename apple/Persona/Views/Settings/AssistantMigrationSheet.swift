#if os(iOS)
import SwiftUI

struct AssistantMigrationSheet: View {
    @Environment(AppModel.self) private var app
    @State private var model: AssistantMigrationModel?

    var body: some View {
        let owner = AssistantMigrationModel.Owner(app)
        Group {
            if let model, model.owner == owner {
                MigrationWizard(model: model)
                    .id(ObjectIdentifier(model))
            } else if owner.config == nil {
                Text("Connect to your Persona server to continue.")
            } else {
                ProgressView()
            }
        }
        .navigationTitle("Move your assistant")
        .navigationBarTitleDisplayMode(.inline)
        .dynamicTypeSize(...Theme.interfaceLargestTypeSize)
        .task(id: owner) { model = AssistantMigrationModel(app: app, owner: owner) }
    }
}

private struct MigrationWizard: View {
    @Bindable var model: AssistantMigrationModel
    @Environment(\.scenePhase) private var phase
    @State private var confirmingUndo = false
    @State private var confirmingDefault = false

    var body: some View {
        Form {
            if model.unsupported {
                Text("This Persona server doesn't support moving an assistant between computers yet. Update Persona and try again.")
            } else {
                if model.busy { ProgressView().accessibilityLabel("Checking migration") }
                if model.failed {
                    Section {
                        if model.batch?.state.active == true {
                            Text("Couldn't refresh progress. Persona will try again.")
                        } else {
                            Text("Couldn’t check the move. Check your connection and try again.")
                        }
                        if model.batch == nil && model.plan == nil {
                            Button("Try again", action: retry)
                        }
                    }
                }
                if let batch = model.batch {
                    result(batch)
                } else if let plan = model.plan {
                    review(plan)
                } else {
                    setup
                }
            }
        }
        .disabled(model.busy)
        .task(id: model.revision) { await model.run() }
        .task(id: phase == .active && !model.busy && model.batch != nil ? model.revision : nil) {
            if phase == .active && !model.busy { await model.poll() }
        }
    }

    private func retry() { model.reload() }

    private func back() { model.setup() }

    private func computer(_ id: String) -> String {
        guard let name = model.machines.first(where: { $0.id == id })?.name, !name.isEmpty else {
            return String(localized: "Another computer")
        }
        return name
    }

    @ViewBuilder private var setup: some View {
        if let recent = model.recent {
            Button { model.restore() } label: { LabeledContent("Last move", value: recent.state.label) }
                .accessibilityIdentifier("assistant-migration-recent")
        }
        Section {
            if let source = model.machines.first(where: { $0.id == model.source }) {
                LabeledContent("Runs On", value: computer(source.id) + " · " + MigrationText.connection(source.online))
            } else {
                LabeledContent("Runs On", value: computer(model.source))
            }
            if model.defaultChanged { Text("Default computer updated.") }
            if model.candidates.isEmpty {
                if !model.busy { Text("Connect another computer to this assistant before moving.") }
            } else {
                Text("Destination computer").font(Theme.Font.labelStrong)
                ForEach(model.candidates) { machine in
                    let name = computer(machine.id) + " · " + MigrationText.connection(machine.online)
                    CheckRow(on: machine.id == model.target, title: name, id: "assistant-migration-target-" + machine.id) {
                        model.target = machine.id
                    } content: { Text(verbatim: name) }
                }
            }
        } footer: {
            Text("Move your main chat and the work that depends on it to another computer. You can review the exact scope before anything changes.")
        }
        Section {
            SettingsSwitchRow(title: String(localized: "Include other chats"), symbol: Theme.Icon.messages,
                              accessibilityID: "assistant-migration-others", isOn: $model.includeOtherConversations)
            SettingsSwitchRow(title: String(localized: "Move Inbox AI twin"), symbol: Theme.Icon.inbox,
                              accessibilityID: "assistant-migration-twin", isOn: $model.moveInboxTwin)
            SettingsSwitchRow(title: String(localized: "Copy assistant files"), symbol: Theme.Icon.folder,
                              accessibilityID: "assistant-migration-files", isOn: $model.includeFiles)
        } footer: {
            Text("Files with the same name won’t be overwritten. Spaces need a separate review.")
        }
        if !model.target.isEmpty {
            ReadinessCard(title: computer(model.target), tone: .neutral, choices: [
                .init(id: "assistant-migration-preview", title: String(localized: "Check what will move"), action: model.preview),
                .init(id: "assistant-migration-default-only", title: String(localized: "Only change the default computer"),
                      disabled: !model.canChangeDefault, action: { confirmingDefault = true })
            ], symbol: Theme.Icon.machines)
            .alert(isPresented: $confirmingDefault) {
                Alert(title: Text("Change the default computer?"),
                      message: Text("Only new conversations will use this computer. Nothing else will move."),
                      primaryButton: .default(Text(computer(model.target)), action: model.setDefaultOnly), secondaryButton: .cancel())
            }
        }
    }

    @ViewBuilder private func review(_ plan: MigrationPlan) -> some View {
        Section("Review the move") {
            LabeledContent("Runs On", value: computer(plan.sourceMachineId))
            LabeledContent("Destination computer", value: computer(plan.target.machineId))
            Text(MigrationText.connection(plan.target.online))
            LabeledContent("Assistant compatibility", value: MigrationText.compatibility(plan.target.launcherState))
            if let name = plan.target.launcherName { Text(name) }
            LabeledContent("Replacement on target", value: MigrationText.compatibility(plan.target.mappingState))
            if let reason = plan.target.reasonCode { Text(MigrationText.reason(reason)) }
        }
        if !plan.blockers.isEmpty {
            Section("Can't move yet") {
                ForEach(plan.blockers, id: \.self) { Text(MigrationText.reason($0)) }
            }
        }
        if !plan.notices.isEmpty {
            Section("Good to know") {
                ForEach(plan.notices, id: \.self) { Text(MigrationText.reason($0)) }
            }
        }
        Section("Selected, skipped and conflicts") {
            ForEach(plan.counts) { count in
                LabeledContent(MigrationText.kind(count.kind) + " · " + count.status.label, value: count.count.formatted())
            }
            MigrationRow(item: plan.defaultMachine)
            MigrationRow(item: plan.inboxTwin)
        }
        Section("Conversations") {
            ForEach(plan.conversations) { item in
                let title = item.title ?? MigrationText.kind(item.kind)
                CheckRow(on: item.included, title: title + " · " + item.status.label,
                         id: "assistant-migration-conversation-" + item.id) {
                    model.toggle(item)
                } content: { MigrationRow(item: item) }
                .disabled(!item.selectable)
            }
        }
        inventory(plan.tasks, "Scheduled tasks")
        inventory(plan.files, "Personal notes and drafts")
        inventory(plan.spaces, "Spaces to review separately")
        Section {
            Button("Change choices", action: back)
            Button { model.confirm() } label: {
                Text("Move assistant to \(computer(plan.target.machineId))")
            }
            .disabled(!plan.executable)
            .accessibilityIdentifier("assistant-migration-confirm")
        } footer: {
            if !plan.executable { Text("Resolve the blockers and check again before moving.") }
            else if plan.includeFiles && plan.filesPreservedOnUndo { Text("Undo keeps copied files.") }
        }
    }

    @ViewBuilder private func inventory(_ items: [MigrationItem], _ title: LocalizedStringKey) -> some View {
        if !items.isEmpty {
            Section { ForEach(items) { MigrationRow(item: $0) } } header: { Text(title) }
        }
    }

    @ViewBuilder private func result(_ batch: MigrationBatch) -> some View {
        Section {
            LabeledContent("Destination computer", value: computer(batch.plan.target.machineId))
            Text(batch.state.label).font(Theme.Font.heading).accessibilityIdentifier("assistant-migration-state")
            if batch.state.active { ProgressView() }
            if batch.filesPreserved { Text("Copied personal files remain on the destination computer after undo.") }
            else if batch.plan.includeFiles && batch.plan.filesPreservedOnUndo { Text("Undo keeps copied files.") }
        }
        Section("Migration steps") {
            ForEach(batch.steps, id: \.stepKey) { item in
                MigrationRow(item: item)
                if item.failure {
                    DisclosureSection {
                        LabeledContent("Batch ID", value: item.batchId ?? batch.id)
                        if let reason = item.reasonCode { Text(verbatim: reason) }
                        if let path = item.path { Text(verbatim: path) }
                        if let error = item.error { Text(verbatim: error) }
                    } label: { Text("Error and technical details") }
                    .headerIdentifier("assistant-migration-details-" + item.stepKey)
                    .textSelection(.enabled)
                }
            }
        }
        if !batch.state.active {
            Section {
                if batch.canRetry {
                    Button("Retry failures") { model.retry() }.accessibilityIdentifier("assistant-migration-retry")
                }
                ReadinessCard(title: String(localized: "Last move"), detail: batch.state.label, tone: .neutral,
                              choices: resultChoices(batch), symbol: Theme.Icon.recent)
                    .alert(isPresented: $confirmingUndo) {
                        Alert(title: Text("Undo this move?"),
                              message: Text("Restore the previous settings and conversations. Copied files won’t be deleted."),
                              primaryButton: .destructive(Text("Undo move"), action: model.undo), secondaryButton: .cancel())
                    }
            }
        }
    }

    private func resultChoices(_ batch: MigrationBatch) -> [ReadinessChoice] {
        var choices: [ReadinessChoice] = []
        if batch.canUndo {
            choices.append(.init(id: "assistant-migration-undo", title: String(localized: "Undo move"), action: { confirmingUndo = true }))
        }
        choices.append(.init(id: "assistant-migration-new", title: String(localized: "Start another move"), action: model.setup))
        return choices
    }
}

private extension MigrationItem {
    var stepKey: String { kind + ":" + id }
}

private struct MigrationRow: View {
    let item: MigrationItem

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if let title = item.title, !title.isEmpty { Text(title) }
            else { Text(MigrationText.kind(item.kind)) }
            Text(item.status.label).font(Theme.Font.secondary).foregroundStyle(.secondary)
            if let reason = item.reasonCode { Text(MigrationText.reason(reason)).font(Theme.Font.secondary) }
        }
        .accessibilityElement(children: .combine)
    }
}
#endif
