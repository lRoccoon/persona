import BeautifulUI
import PersonaWire
import SwiftUI

/// Inline invalid model ID notice + one-tap slug suggestion button (shared across settings forms).
struct ModelIDValidationHint: View {
    var text: String
    var candidates: [(id: String, name: String)] = []
    var accessibilityPrefix: String
    var onFix: (String) -> Void

    var body: some View {
        let cleaned = ModelID.cleaned(text)
        if !cleaned.isEmpty, let problem = ModelID.problem(cleaned)?.text {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Label(problem, systemImage: Theme.Icon.error)
                    .font(Theme.Font.label)
                    .foregroundStyle(Theme.danger)
                    .accessibilityIdentifier("\(accessibilityPrefix).problem")
                if let suggestion = ModelID.suggestedSlug(for: text, candidates: candidates) {
                    Button {
                        Haptics.tap()
                        onFix(suggestion)
                    } label: {
                        Text("Use “\(suggestion)”").lineLimit(1)
                    }
                    .buttonStyle(.borderless)
                    .font(Theme.Font.label)
                    .accessibilityIdentifier("\(accessibilityPrefix).suggestion")
                }
            }
        }
    }
}

struct ModelPurposeRoute: Hashable, Identifiable { var id: String }

/// The hub supplies the catalog so newly added consumers appear without another client-side list.
struct ModelConfigurationView: View {
    /// In Model Settings' own sheet (`ModelConfigurationLink`). A Mac sheet does not push (it shrank and cut the form off,
    /// #1170): there a category opens over it in a sheet of its own (#1248). In Settings it pushes, as on iOS.
    var inSheet = false
    /// Sheets opened from other pages keep their existing Model Settings title and navigation.
    var showsAdvancedProviders = true
    /// Whose model settings (`ModelSettingsOwner`): the current assistant's, or the default's for what runs on it.
    var owner: ModelSettingsOwner = .current
    @Environment(AppModel.self) private var app
    @State private var page = ModelConfigurationModel()
    @State private var profiles = ModelProfilesModel()
    @State private var switchAll = ModelSwitchAllModel()
    @State private var advancedExpanded = false
    @State private var editing: ModelPurposeRoute?
    @State private var editingCollaborationRole: CollaborationRoleEditSession?
    #if DEBUG
    @State private var debugRoleOpened = false
    #endif
    @State private var selectedProfile: ModelProfileSheetRoute?
    @State private var creatingProfile = false

    private var showsCollaborationRoles: Bool {
        showsAdvancedProviders && owner == .current && app.collaborationRolesEnabled
    }

    private var collaborationRoleScope: AssistantSettingsRequestScope? {
        guard showsCollaborationRoles else { return nil }
        return AssistantSettingsRequestScope(group: app.hub?.group ?? "", manager: app.assistantManagerID ?? app.assistantConfig?.manager)
    }

    #if DEBUG
    /// `-openCollaborationRole <handle>`: opens that role's editor for screenshots once the catalog is loaded.
    private func openCollaborationRoleIfAsked() {
        guard !debugRoleOpened, showsCollaborationRoles,
              let id = UserDefaults.standard.string(forKey: "openCollaborationRole"),
              let catalog = app.modelRoles.catalog, let role = catalog.roles[id] else { return }
        debugRoleOpened = true
        editingCollaborationRole = CollaborationRoleEditSession(
            originalID: id,
            role: role,
            revision: catalog.revision,
            configuredDefault: catalog.supportsRoleDispatch ? id == catalog.defaultRole : nil,
            reservedHandles: Set(catalog.roles.keys).union(catalog.roles.values.flatMap(\.aliases))
        )
    }
    #endif

    var body: some View {
        SettingsForm {
            if let error = page.error {
                Section {
                    Label(error, systemImage: Theme.Icon.error).font(Theme.Font.label).foregroundStyle(Theme.danger)
                    Button("Reload [Lark Chat Pins View 7bdd5c]") { Task { await page.load() } }.lineLimit(1)
                }
            }
            if page.loading && !page.loaded {
                ProgressView().frame(maxWidth: .infinity).padding(.vertical, Theme.Space.xl)
            }
            if !page.purposes.isEmpty {
                Section {
                    ForEach(page.effectiveOverviewItems(roleCatalog: showsCollaborationRoles ? app.modelRoles.catalog : nil)) { entry in
                        overviewRow(entry)
                    }
                    overviewPresetsRow
                } header: {
                    if showsCollaborationRoles {
                        Text("Daily models")
                    } else {
                        Text("Running right now")
                    }
                }
                .accessibilityIdentifier("model-effective-overview")
            }
            if page.switchAllSupported && !switchAll.unavailable {
                Section {
                    switchAllEntryRow
                } footer: {
                    if let pinned = switchAll.pinnedEntrySummary {
                        Text(pinned)
                            .accessibilityIdentifier("switch-all-pinned-count")
                    }
                }
            }
            if page.switchAllSupported && !switchAll.unavailable,
               switchAll.applied != nil || switchAll.undone || switchAll.undoError != nil {
                switchAllFeedbackSection
            }
            if showsCollaborationRoles {
                CollaborationRolesSection(roles: app.modelRoles, providers: page.providers, editing: $editingCollaborationRole)
            }
            ModelProfilesSection(
                profiles: profiles,
                onSelect: { selectedProfile = ModelProfileSheetRoute(id: $0.id) },
                onCreate: { profiles.clearErrors(); creatingProfile = true },
                onDeactivate: { Task { await deactivateProfile() } },
                onRollback: { Task { await rollbackProfile() } },
                onRetry: { Task { await profiles.load() } }
            )
            if !page.categories.isEmpty {
                Section {
                    ForEach(page.categories + page.independentPurposes) { category in
                        categoryLink(category)
                            .accessibilityIdentifier("model-purpose-\(category.id)")
                    }
                } header: {
                    Text("Choose models for each use.")
                } footer: {
                    Text("Categories provide defaults. A separately configured use keeps its own settings. Changes take effect from the next run.")
                        .font(Theme.Font.caption)
                }
            } else if page.loaded && page.error == nil {
                EmptyStateView(symbol: Theme.Icon.model, title: String(localized: "No Model Configuration Yet"), message: String(localized: "Connect to a hub that supports model configuration by category to set it up here."))
                    .listRowBackground(Color.clear)
            }
            if !page.categories.isEmpty || showsAdvancedProviders {
                Section {
                    DisclosureSection(isExpanded: $advancedExpanded) {
                        if !page.categories.isEmpty {
                            VStack(alignment: .leading, spacing: Theme.Space.l) {
                                ForEach(page.categories) { category in
                                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                        Text(category.name).font(Theme.Font.labelStrong)
                                        Text((category.uses ?? []).map(\.name).joined(separator: "、"))
                                            .font(Theme.Font.label).foregroundStyle(.secondary)
                                    }
                                }
                            }
                            .padding(.vertical, Theme.Space.s)
                            .accessibilityIdentifier("model-config-scope")
                        }
                        if showsAdvancedProviders {
                            NavigationLink(value: ModelLaunchersRoute()) {
                                SettingsRow(title: String(localized: "Providers and Keys"), symbol: Theme.Icon.model, tint: Theme.ai)
                            }
                            .lineLimit(1)
                            .accessibilityIdentifier("settings-model-providers")
                            NavigationLink(value: DiscoveredToolsRoute()) {
                                SettingsRow(title: String(localized: "Discovered local tools"), symbol: Theme.Icon.machines, tint: Theme.ai)
                            }
                            .lineLimit(1)
                            .accessibilityIdentifier("settings-discovered-tools")
                        }
                    } label: {
                        // On the label: on the whole section it would replace the scope's and the providers row's own.
                        Text("Advanced").font(Theme.Font.body).lineLimit(1)
                            .accessibilityIdentifier("model-config-advanced")
                    }
                } footer: {
                    Text("Manage connections and keys. Choose how a model runs inside each use's advanced settings.")
                }
            }
        }
        .themedPage()
        .detailTitle(showsAdvancedProviders ? String(localized: "Models") : String(localized: "Model Settings [Launcher Model Picker 8cbcf7]"))
        .navigationBarTitleDisplayMode(.inline)
        .task(id: collaborationRoleScope) {
            if collaborationRoleScope != nil { await app.modelRoles.load() }
        }
        .onChange(of: collaborationRoleScope) { _, _ in editingCollaborationRole = nil }
        .onChange(of: owner) { _, nextOwner in
            switchAll.owner = nextOwner
            switchAll.revisionProvider = { page.overridesRevision }
            switchAll.catalogReloader = { await reloadModelSettings() }
            Task { await reloadModelSettings() }
        }
        #if DEBUG
        .onChange(of: app.modelRoles.catalog, initial: true) { _, _ in openCollaborationRoleIfAsked() }
        #endif
        .sheet(item: $editingCollaborationRole) { session in
            CollaborationRoleEditor(
                session: session, roles: app.modelRoles, providers: page.providers, api: collaborationRoleScope?.api(app),
                onClose: { editingCollaborationRole = nil },
                onChanged: {
                    editingCollaborationRole = nil
                    await reloadModelSettings()
                }
            )
        }
        .sheet(item: $selectedProfile) { route in
            ModelProfileSheet(
                profileID: route.id,
                profiles: profiles,
                purposes: page.purposes,
                providers: page.providers,
                pinnedOverrides: page.pinnedChildOverrides,
                onChanged: { await page.load() },
                onClose: { selectedProfile = nil }
            )
        }
        .sheet(isPresented: $creatingProfile) {
            CreateModelProfileSheet(
                profiles: profiles,
                onCreated: { await page.load() },
                onClose: { creatingProfile = false }
            )
        }
        .task {
            page.owner = owner
            profiles.owner = owner
            switchAll.owner = owner
            switchAll.revisionProvider = { page.overridesRevision }
            switchAll.catalogReloader = { await reloadModelSettings() }
            await reloadModelSettings()
        }
        .refreshable {
            async let settings: Void = reloadModelSettings()
            if showsCollaborationRoles { await app.modelRoles.load(force: true) }
            await settings
        }
    }

    private func reloadModelSettings() async {
        async let configLoad: Void = page.load()
        async let profilesLoad: ModelProfilesCatalog? = profiles.load()
        _ = await (configLoad, profilesLoad)
        if page.switchAllSupported && !switchAll.unavailable {
            await switchAll.loadPinCounts()
        }
    }

    private var switchAllEntryRow: some View {
        NavigationLink {
            ModelSwitchAllView(model: switchAll)
        } label: {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text("Switch all models… [Switch All]")
                    .font(Theme.Font.body)
                    .lineLimit(1)
                Text("Move every default to another model source in one step. [Switch All]")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
            }
            .padding(.vertical, Theme.Space.xxs)
        }
        .accessibilityIdentifier("switch-all-open")
    }

    @ViewBuilder private var switchAllFeedbackSection: some View {
        Section {
            if let applied = switchAll.applied {
                NoticeBanner(
                    text: String(localized: "Switched \(applied.changes.count). [Switch All]"),
                    tone: .neutral,
                    lineLimit: nil
                ) {
                    if applied.undoReceipt != nil {
                        Button {
                            Haptics.tap()
                            Task {
                                if await switchAll.runUndo() {
                                    Haptics.success()
                                    app.toast = Toast(String(localized: "Switch undone. [Switch All]"), style: .success)
                                } else {
                                    Haptics.error()
                                }
                            }
                        } label: {
                            if switchAll.busy == .undo {
                                ProgressView().controlSize(.small)
                            } else {
                                Text("Undo [Switch All]").buttonLabelLine()
                            }
                        }
                        .disabled(switchAll.busy != nil)
                        .accessibilityIdentifier("switch-all-undo")
                    }
                }
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier("switch-all-done")
            } else if switchAll.undone {
                NoticeBanner(
                    text: String(localized: "Switch undone. [Switch All]"),
                    tone: .neutral,
                    lineLimit: nil
                )
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier("switch-all-undone")
            }
            if let undoError = switchAll.undoError {
                NoticeBanner(text: undoError, tone: .danger, lineLimit: nil)
                    .listRowInsets(EdgeInsets())
                    .listRowBackground(Color.clear)
                    .accessibilityIdentifier("switch-all-undo-error")
            }
        }
    }

    private func deactivateProfile() async {
        if await profiles.deactivate() {
            Haptics.success()
            app.toast = Toast(String(localized: "Active scheme turned off. Live model settings unchanged."), style: .success)
            await page.load()
        } else {
            Haptics.error()
        }
    }

    private func rollbackProfile() async {
        if await profiles.rollback() {
            Haptics.success()
            app.toast = Toast(String(localized: "Rolled back to previous configuration [Model Profiles]"), style: .success)
            await page.load()
        } else {
            Haptics.error()
        }
    }

    private func resetPinnedPurpose(_ purpose: ModelPurpose) async {
        if await page.resetPurposeOverride(purpose) {
            Haptics.success()
            app.toast = Toast(String(localized: "\(purpose.name) now follows defaults"), style: .success)
        } else {
            Haptics.error()
        }
    }

    private func overviewRow(_ entry: ModelConfigurationModel.EffectiveOverviewEntry) -> some View {
        HStack(alignment: .center, spacing: Theme.Space.s) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(spacing: Theme.Space.xs) {
                    Text(entry.slot.title).font(Theme.Font.body).lineLimit(1)
                    if entry.pinned {
                        Chip(text: String(localized: "Pinned [Model Configuration]"), look: .tint(Theme.accent), compact: true)
                    }
                }
                Text(entry.resolvedText.isEmpty ? String(localized: "Not set up") : entry.resolvedText)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                if let origin = entry.originLabel {
                    Text(origin)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }
            if entry.pinned, let pinnedPurpose = entry.purpose {
                Spacer(minLength: Theme.Space.s)
                Button {
                    Task { await resetPinnedPurpose(pinnedPurpose) }
                } label: {
                    if page.resettingPurposeID == pinnedPurpose.id {
                        ProgressView().controlSize(.small)
                    } else {
                        Text(page.followTargetLabel(for: pinnedPurpose, activeProfileName: profiles.activeProfile?.displayName)).buttonLabelLine()
                    }
                }
                .buttonStyle(.borderless)
                .font(Theme.Font.label)
                .disabled(page.resettingPurposeID != nil || page.loading || page.saving)
                .accessibilityIdentifier("overview-reset-\(pinnedPurpose.id)")
            }
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityIdentifier("overview-slot-\(entry.id)")
    }

    private var overviewPresetsRow: some View {
        let presetNames = profiles.activeProfile.map { $0.tiers.keys.sorted() } ?? []
        let detail: String = if let active = profiles.activeProfile {
            presetNames.isEmpty
                ? String(localized: "No Agent presets defined in this profile.")
                : "\(active.displayName) · \(presetNames.joined(separator: " · "))"
        } else {
            String(localized: "No scheme is active")
        }
        return VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            Text("Agent Presets [Model Profiles]").font(Theme.Font.body).lineLimit(1)
            Text(detail).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(2)
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityIdentifier("overview-slot-presets")
    }

    @ViewBuilder private func categoryLink(_ category: ModelPurpose) -> some View {
        NavigationLink(value: ModelPurposeRoute(id: category.id)) { categoryLabel(category) }
    }

    private func categoryLabel(_ category: ModelPurpose) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(spacing: Theme.Space.xs) {
                Text(category.id == "lark.agent" ? String(localized: "Lark /agent") : category.name).font(Theme.Font.body).lineLimit(1)
                if ModelConfigurationModel.hasChildOverride(category) {
                    Chip(text: String(localized: "Pinned [Model Configuration]"), look: .tint(Theme.accent), compact: true)
                }
            }
            // What the use is for, in the hub's sentence (#5806); a hub from before sends none, and the row is as it was.
            if let note = category.purposeNote {
                Text(note).font(Theme.Font.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("model-purpose-note-\(category.id)")
            }
            Text(page.modelSummary(category))
                .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
            if ModelConfigurationModel.followsCategory(category) {
                Text(page.inheritanceStatus(category)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            if let resolvedOrigin = category.effectiveResolved?.originLabel, !resolvedOrigin.isEmpty {
                Text(resolvedOrigin).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            if let warning = category.effectiveResolved?.warning, !warning.isEmpty {
                Text(warning).font(Theme.Font.caption).foregroundStyle(Theme.danger).lineLimit(2)
            } else if let limit = category.limit {
                ModelLimitLine(limit: limit, font: Theme.Font.caption)
            } else if let status = category.status, !status.isEmpty, status != "未验证" { // i18n-ignore: status value from the hub
                Text(status).font(Theme.Font.caption).foregroundStyle(Theme.cautionText)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
    }
}

/// A use whose connection the hub has paused (quota used up, busy): a warning, counted down while it shows.
private struct ModelLimitLine: View {
    var limit: ModelLimit
    var font: Font

    var body: some View {
        TimelineView(.periodic(from: .now, by: limit.until.timeIntervalSinceNow < 90 ? 1 : 30)) { context in
            Label {
                Text(limit.text(now: context.date)).foregroundStyle(Theme.cautionText)
            } icon: {
                ThemedIcon(Theme.Icon.error).foregroundStyle(Theme.caution)
            }
            .font(font).lineLimit(2)
        }
        .accessibilityIdentifier("model-limit")
    }
}

struct ModelPurposeEditorView: View {
    var purposeID: String
    /// In a sheet of its own. On a Mac that sheet's bottom row is the way out: Cancel (asking first when there are edits)
    /// and Save, which closes it once saved (#1248).
    var inSheet = false
    /// Whose model settings (`ModelSettingsOwner`): the current assistant's, or the default's for what runs on it.
    var owner: ModelSettingsOwner = .current
    @Environment(\.dismiss) private var dismiss
    @Environment(AppModel.self) private var model
    @State private var page = ModelConfigurationModel()
    @State private var confirmReload = false
    @State private var advancedExpanded = false
    /// A launcher provider's /model list (#943) for `listFor`; nil: none to pick from (not loaded, older hub, none).
    @State private var launcherList: LauncherModels?
    @State private var listFor = ""
    @State private var listLoading = false
    @State private var listError: String?

    var body: some View {
        SettingsForm {
            if let error = page.error {
                Section {
                    Label(error, systemImage: Theme.Icon.error).font(Theme.Font.label).foregroundStyle(Theme.danger)
                        .accessibilityIdentifier("model-config-error")
                    Button("Reload [Lark Chat Pins View 7bdd5c]") { reload() }.lineLimit(1)
                        .disabled(page.saving || page.loading)
                        .accessibilityIdentifier("model-config-reload")
                }
            }
            if let purpose = page.purpose {
                let resolved = purpose.effectiveResolved
                let sameResolvedProvider = page.draft.provider == nil || page.draft.provider == purpose.effective.provider
                let scopedResolved = sameResolvedProvider ? resolved : nil
                let draftModelText = (page.draft.model ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                let localDefault = listFor == listProvider ? launcherList?.localDefault : nil
                let activeWarning: String? = {
                    if draftModelText.isEmpty, let w = localDefault?.warning, !w.isEmpty { return w }
                    if sameResolvedProvider, !( !draftModelText.isEmpty && resolved?.ignoredModel != nil ),
                       let w = resolved?.warning, !w.isEmpty { return w }
                    return nil
                }()
                let activeWarningTarget: String? = {
                    if draftModelText.isEmpty, let w = localDefault?.warning, !w.isEmpty, let target = localDefault?.settingsTarget {
                        return "agent:\(target)"
                    }
                    if sameResolvedProvider {
                        return resolved?.warningTarget ?? resolved?.jumpTarget
                    }
                    return localDefault?.settingsTarget.map { "agent:\($0)" }
                }()
                let resolvedEffortCode = resolved?.effort?.isEmpty == false ? resolved?.effort : purpose.effective.effort
                let resolvedModelID = resolved?.model?.isEmpty == false ? resolved?.model : purpose.effective.model
                let resolvedIsOrch = OrchestratorModelLogic.isOrchestratorModelID(resolvedModelID)
                let resolvedOrchestrator = resolved?.orchestrator ?? purpose.effective.orchestrator
                let catalogModels = listFor == listProvider ? (launcherList?.models ?? []) : []
                let effortModel = !draftModelText.isEmpty ? draftModelText : (page.draft.provider == nil ? (purpose.effective.model ?? resolved?.model) : (modelListProvider?.model ?? resolved?.model))
                let inheritedOrch = (page.followLabel != nil && draftModelText.isEmpty && page.draft.provider == nil && purpose.override.orchestrator == nil)
                    ? (resolved?.orchestrator ?? purpose.effective.orchestrator) : nil
                let orchestratorDefaults = OrchestratorModelLogic.resolveRoleDefaults(
                    models: catalogModels,
                    selectedModel: effortModel,
                    inherited: inheritedOrch,
                    localDefault: localDefault?.orchestrator
                )
                let effortLevels = ModelConfigurationModel.filteredEffortLevels(
                    for: effortModel,
                    in: listFor == listProvider ? launcherList : nil,
                    resolved: scopedResolved,
                    currentEffort: page.draft.effort,
                    allowOff: purpose.kind == "api" || purpose.id == "inbox.triage"
                )
                let defaultEffort = ModelConfigurationModel.resolvedDefaultEffort(
                    for: effortModel,
                    in: listFor == listProvider ? launcherList : nil,
                    resolved: scopedResolved
                )

                Section("In Effect") {
                    if page.followLabel != nil {
                        LabeledContent("Configuration", value: page.inheritanceStatus(purpose))
                            .accessibilityIdentifier("model-config-inheritance")
                    }
                    LabeledContent("Model [Assistant View c98e11]", value: page.modelSummary(purpose))
                    if !resolvedIsOrch, let resolvedEffort = resolvedEffortCode.flatMap(ModelConfigurationModel.resolvedEffortDisplay), !resolvedEffort.isEmpty {
                        LabeledContent("Thinking Effort", value: resolvedEffort)
                            .accessibilityIdentifier("model-config-resolved-effort")
                    }
                    if resolvedIsOrch, let orch = resolvedOrchestrator?.normalized() {
                        if let planner = orch.planner {
                            LabeledContent("Planner [Orchestrator Short]", value: OrchestratorModelLogic.roleDisplayName(planner, models: catalogModels))
                                .accessibilityIdentifier("model-config-resolved-planner")
                        }
                        if let executor = orch.executor {
                            LabeledContent("Executor [Orchestrator Short]", value: OrchestratorModelLogic.roleDisplayName(executor, models: catalogModels))
                                .accessibilityIdentifier("model-config-resolved-executor")
                        }
                    }
                    if let originLabel = resolved?.originLabel, !originLabel.isEmpty {
                        LabeledContent("Resolved from", value: originLabel)
                            .accessibilityIdentifier("model-config-resolved-origin")
                    }
                    if let jumpTarget = ModelConfigurationModel.parseOriginJumpTarget(resolved?.jumpTarget) {
                        originJumpLink(target: jumpTarget)
                            .accessibilityIdentifier("model-config-origin-jump")
                    }
                    if let mode = page.permissionModeInEffect {
                        LabeledContent("Permissions", value: SessionModes.mode(mode)?.title ?? SessionModes.listedOption(mode).title)
                            .accessibilityIdentifier("model-config-permission-in-effect")
                    }
                    if let limit = purpose.limit {
                        ModelLimitLine(limit: limit, font: Theme.Font.label)
                    } else if let status = purpose.status, !status.isEmpty {
                        Text(status).font(Theme.Font.label).foregroundStyle(.secondary)
                    }
                }
                if let activeWarning {
                    Section("Local Configuration Notice") {
                        Label(activeWarning, systemImage: Theme.Icon.error)
                            .font(Theme.Font.label)
                            .foregroundStyle(Theme.danger)
                            .accessibilityIdentifier("model-config-local-warning")
                        if let jumpTarget = ModelConfigurationModel.parseOriginJumpTarget(activeWarningTarget) {
                            originJumpLink(target: jumpTarget)
                                .accessibilityIdentifier("model-config-warning-jump")
                        }
                    }
                }
                if let policy = purpose.extensionCandidates {
                    ExtensionModelCandidatesView(page: page, policy: policy)
                }
                Section {
                    if purpose.supports("model") {
                        if purpose.kind == "plugin" { pluginModelPicker }
                        else if let choice = launcherChoice {
                            launcherModelRow(choice)
                        } else if listLoading && listFor == listProvider {
                            HStack {
                                Text("Model [Model Configuration View 7986d5]")
                                Spacer()
                                Text("Loading model list…").foregroundStyle(.secondary).lineLimit(1)
                                ProgressView().controlSize(.small)
                            }
                        } else {
                            TextField(ModelConfigurationModel.resolvedModelDisplay(scopedResolved) ?? String(localized: "Model (leave empty for default)"), text: optional(\.model))
                                .font(Theme.Font.body.monospaced())
                                .textInputAutocapitalization(.never).autocorrectionDisabled()
                                .accessibilityIdentifier("model-config-model")
                            ModelIDValidationHint(text: page.draft.model ?? "", accessibilityPrefix: "model-config-model") {
                                page.draft.model = $0
                            }
                            if let listError, listFor == listProvider {
                                HStack {
                                    Text("Couldn't load the model list: \(listError)").font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(2)
                                    Spacer(minLength: Theme.Space.s)
                                    Button("Retry [Components b8784c]") { Task { await loadList(refresh: true) } }.buttonStyle(.borderless).lineLimit(1)
                                }
                            }
                        }
                    }
                    if page.supportsOrchestrator {
                        OrchestratorPickerSection(
                            value: $page.draft.orchestrator,
                            models: catalogModels,
                            defaults: orchestratorDefaults,
                            disabled: page.saving || page.loading,
                            accessibilityPrefix: "model-config-orchestrator"
                        )
                    }
                    if page.allowsEffort {
                        Picker("Thinking Effort", selection: optional(\.effort)) {
                            Text(ModelConfigurationModel.followDefaultEffortLabel(defaultEffort)).tag("")
                            ForEach(effortLevels, id: \.self) { level in
                                Text(ModelConfigurationModel.resolvedEffortDisplay(level) ?? level).tag(level)
                            }
                        }
                        .lineLimit(1)
                        .accessibilityIdentifier("model-config-effort")
                    }
                    if !page.permissionModes.isEmpty {
                        Picker(page.isInboxAgent ? String(localized: "Inbox Permissions") : String(localized: "Permissions"),
                               selection: optional(\.permissionMode)) {
                            Text(page.permissionModeDefaultLabel).tag("")
                            ForEach(page.permissionModes) { Text($0.title).tag($0.id) }
                            if let mode = page.draft.permissionMode, !page.permissionModes.contains(where: { $0.id == mode }) {
                                Text(SessionModes.listedOption(mode).title).tag(mode)
                            }
                        }
                        .lineLimit(1)
                        .accessibilityIdentifier("model-config-permission")
                    }
                } header: {
                    Text("Model Settings [Model Configuration View 082a73]")
                } footer: {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Text("Changes take effect from the next run. Current tasks aren't interrupted and past data isn't reprocessed. Permission settings don't change with the model.")
                        if let hint = page.permissionModeHint {
                            Text(hint)
                                .foregroundStyle(page.draft.permissionMode == "bypassPermissions" ? Theme.danger : .secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        if let note = Self.defaultAssistantNote(owner: owner, model: model) {
                            Text(note)
                        }
                    }
                }
                .disabled(page.saving || page.loading)
                Section {
                    DisclosureSection(isExpanded: $advancedExpanded) {
                        if purpose.supports("provider") { providerPicker }
                        if !page.runtimes.isEmpty { runtimePicker }
                        if let source = purpose.inheritedFrom, !source.isEmpty {
                            LabeledContent("Inherited From", value: page.isAgentsOverride ? String(localized: "Agents") : page.isLarkAgent ? String(localized: "Conversation defaults") : source)
                        }
                        Text(advancedExplanation).font(Theme.Font.caption).foregroundStyle(.secondary)
                    } label: {
                        Text("Advanced").lineLimit(1)
                            .accessibilityIdentifier("model-config-advanced")
                    }
                }
                .disabled(page.saving || page.loading)
                Section {
                    Button {
                        page.restoreInheritance()
                    } label: {
                        Label(page.followLabel ?? String(localized: "Restore Default"), systemImage: Theme.Icon.undo).lineLimit(1)
                    }
                    .accessibilityIdentifier("model-config-restore")
                    .disabled(page.saving || page.loading || page.conflict || page.draft.isEmpty)
                } footer: {
                    Text("Changes take effect from the next run. Current tasks aren't interrupted and past data isn't reprocessed. Permission settings don't change with the model.")
                }
            } else if page.loading {
                ProgressView().frame(maxWidth: .infinity).padding(.vertical, Theme.Space.xl)
            }
        }
        .themedPage()
        .detailTitle(page.isLarkAgent ? String(localized: "Lark /agent") : page.purpose?.name ?? String(localized: "Model Settings [Launcher Model Picker 8cbcf7]"))
        .navigationBarTitleDisplayMode(.inline)
        .pageToolbar {
            ToolbarItem(placement: .topBarTrailing) { saveButton }
        }
        .task(id: purposeID) {
            // Before its first request, which keeps the client.
            page.owner = owner
            await page.loadIfNeeded(purposeID: purposeID)
        }
        .task(id: listProvider) { await loadList() }
        .onChange(of: page.draft.model) { _, now in
            if OrchestratorModelLogic.isOrchestratorModelID(now) {
                page.draft.effort = nil
            } else if let trimmed = now?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty {
                page.draft.orchestrator = nil
            } else if !page.supportsOrchestrator {
                page.draft.orchestrator = nil
            }
        }
        .accessibleConfirmationDialog("Reloading discards your unsaved edits.", isPresented: $confirmReload, titleVisibility: .visible) {
            Button("Reload [Lark Chat Pins View 7bdd5c]", role: .destructive) { Task { await page.load(purposeID: purposeID) } }
                .accessibilityIdentifier("model-config-confirm-reload")
        }
    }

    /// Whose settings a default-owned editor changes while another assistant is current; nil for the current assistant's
    /// editor or when no other assistant needs telling apart.
    static func defaultAssistantNote(owner: ModelSettingsOwner, model: AppModel) -> String? {
        guard owner == .defaultAssistant, model.assistantManagerID != nil,
              let name = TranslationModelNote.defaultName(model) else { return nil }
        return String(localized: "These settings belong to the default assistant “\(name)”.")
    }

    private var advancedExplanation: String {
        page.isMainChatOverride
            ? String(localized: "Only applies to the standalone background supervisor. Main chat, direction leads and other conversations keep their own model settings when they handle supervision tasks. Empty fields follow Main Chat. Changing the provider clears the previous model and thinking effort. Choose Follow Main Chat and save to clear the independent settings.")
            : page.isLarkAgent && page.isAgentsOverride // a hub from before #25947: Lark /agent still follows Agents
            ? String(localized: "Only applies to Lark /agent, not other Agents. Empty fields follow Agents. Changing the provider clears the previous model and thinking effort. Choose Follow Agents and save to clear the independent settings.")
            : page.isLarkAgent
            ? String(localized: "Only applies to Lark /agent requests started by the trigger prefix or self-mention, not the main chat or scheduled tasks. Empty fields follow Conversation defaults. Changing the provider clears the previous model and thinking effort. Choose Follow Conversation defaults and save to clear the independent settings.")
            : page.isAgentsOverride
            ? String(localized: "Only applies to the Inbox's AI twin, not other Agents. Empty fields follow Agents. Changing the provider clears the previous model and thinking effort. Choose Follow Agents and save to clear the independent settings.")
            : String(localized: "Every use in this category uses this setting. Leave fields empty to keep the current default. Changing the provider clears the previous model and reasoning effort. Custom model IDs must be supported by the provider.")
    }

    private var hasInvalidModelDraft: Bool {
        guard let purpose = page.purpose, purpose.supports("model") else { return false }
        let cleaned = ModelID.cleaned(page.draft.model ?? "")
        if !cleaned.isEmpty && !ModelID.isValid(cleaned) { return true }
        let catalogModels = listFor == listProvider ? (launcherList?.models ?? []) : []
        return !OrchestratorModelLogic.validationProblems(
            for: page.draft.orchestrator,
            selectedModel: page.activeModelForDraft,
            models: catalogModels
        ).isEmpty
    }

    private var saveButton: some View {
        Button {
            Task {
                if await page.save() {
                    Haptics.success()
                } else {
                    Haptics.error()
                }
            }
        } label: {
            if page.saving { ProgressView() } else { Text("Save").lineLimit(1) }
        }
        .disabled(page.purpose == nil || !page.dirty || page.saving || page.loading || page.conflict || !page.validCandidateChange || hasInvalidModelDraft)
        .accessibilityIdentifier("model-config-save")
    }

    /// The provider whose model list Model picks from (launcher or saved Direct API provider); nil: none.
    private var modelListProvider: ModelProvider? {
        guard let purpose = page.purpose, purpose.kind != "plugin", purpose.supports("model") else { return nil }
        let id = page.draft.provider ?? purpose.effective.provider
        return page.providers.first { $0.id == id && ($0.kind == "launcher" || ($0.kind == "api" && $0.id.hasPrefix("launcher."))) }
    }

    /// The provider ID whose model list Model picks from; "": a plugin's or unmanaged connection.
    private var listProvider: String { modelListProvider?.id ?? "" }

    /// The list as a choice: Default is leaving it empty, which inherits while the provider does too.
    private var launcherChoice: LauncherModelChoice? {
        guard let list = launcherList, listFor == listProvider, !list.models.isEmpty, let purpose = page.purpose else { return nil }
        let resolvedFallback = page.draft.provider == nil ? purpose.effectiveResolved?.model : nil
        let inherited = page.draft.provider == nil && (purpose.override.model ?? "").isEmpty ? (purpose.effective.model ?? resolvedFallback ?? "") : ""
        return LauncherModelChoice(list: list, picked: page.draft.model ?? "", configured: inherited, configuredLabel: String(localized: "Inherited"))
    }

    @ViewBuilder private func originJumpLink(target: ModelConfigurationModel.OriginJumpTarget) -> some View {
        switch target {
        case .purpose(let id):
            NavigationLink(value: ModelPurposeRoute(id: id)) {
                Text(target.buttonTitle).lineLimit(1)
            }
        case .agent(let kind):
            NavigationLink {
                ClaudeSettingsView(agent: kind)
            } label: {
                Text(target.buttonTitle).lineLimit(1)
            }
        case .providers:
            NavigationLink {
                ModelLaunchersView()
            } label: {
                Text(target.buttonTitle).lineLimit(1)
            }
        }
    }

    @ViewBuilder private func launcherModelRow(_ choice: LauncherModelChoice) -> some View {
        if let locked = choice.list.locked {
            // The launcher passes its own --model: a pick would not reach it (saving one fails the hub's check).
            LabeledContent("Model [Model Configuration View 7986d5]") {
                VStack(alignment: .trailing, spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.xs) {
                        Text(choice.unlisted ?? String(localized: "Default [Prompt Composer 844b8c]")).lineLimit(1)
                        ThemedIcon(Theme.Icon.locked).foregroundStyle(.secondary)
                    }
                    Text(locked).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(2)
                }
            }
            .accessibilityIdentifier("model-config-model-locked")
        } else {
            unlockedModelRow(choice)
        }
    }

    /// Footer under the model list: what leaving it empty does, and which computer the list came from.
    private var defaultModelFooter: String {
        if modelListProvider?.kind == "api" {
            return String(localized: "Leave empty to use this provider's default model.")
        }
        let source = launcherList?.machine.map { String(localized: " (from \($0))") } ?? ""
        return page.draft.provider == nil
            ? String(localized: "Leave empty to inherit the setting from the level above. The list matches what you see when you type /model in the terminal\(source).")
            : String(localized: "Leave empty to use this provider's default model. The list matches what you see when you type /model in the terminal\(source).")
    }

    private func unlockedModelRow(_ choice: LauncherModelChoice) -> some View {
        NavigationLink {
            LauncherModelPicker(choice: choice, picked: optional(\.model), refresh: { await loadList(refresh: true) }, allowsCustom: true,
                                defaultFooter: defaultModelFooter)
        } label: {
            LabeledContent("Model [Model Configuration View 7986d5]") {
                VStack(alignment: .trailing, spacing: Theme.Space.xxs) {
                    Text(choice.selected?.displayName ?? choice.unlisted.map { SessionModes.gptModelName($0) ?? $0 } ?? String(localized: "Default [Prompt Composer 844b8c]")).lineLimit(1)
                    if let detail = choice.unlisted != nil ? String(localized: "Not in list") : choice.detail {
                        Text(detail).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
                    }
                }
            }
        }
        .accessibilityIdentifier("model-config-model-list")
    }

    private func loadList(refresh: Bool = false) async {
        let provider = listProvider
        if !refresh, listFor == provider, launcherList != nil || listLoading { return }
        if listFor != provider { launcherList = nil }
        listFor = provider
        listError = nil
        guard !provider.isEmpty, let api = page.requestAPI else { return }
        listLoading = true
        defer { if listFor == provider { listLoading = false } }
        do {
            let list: LauncherModels?
            if modelListProvider?.kind == "api" {
                list = try await api.discoverSavedProviderModels(name: String(provider.dropFirst("launcher.".count)))
            } else {
                list = try await api.providerModels(provider, refresh: refresh, machine: page.purpose?.machineID)
            }
            guard listFor == provider else { return }
            launcherList = list
        } catch {
            guard listFor == provider, !Task.isCancelled else { return }
            listError = error.shown
        }
    }

    private var providerPicker: some View {
        Picker("Model Providers", selection: Binding(get: { page.draft.provider ?? "" }, set: { page.chooseProvider($0) })) {
            Text(page.followLabel ?? String(localized: "Default [Model Configuration View a44f9f]")).tag("")
            ForEach(page.candidates) { provider in
                Text(page.providerOptionLabels[provider.id] ?? provider.name).tag(provider.id)
            }
            if let id = page.draft.provider, !page.candidates.contains(where: { $0.id == id }) {
                Text("\(id) (current) [Model Configuration View ebda83]").tag(id)
            }
        }
        .lineLimit(1)
        .accessibilityIdentifier("model-config-provider")
    }

    /// Main Chat's How It Runs (#2455): the Claude Code CLI or the Agent SDK; "" follows the default (the CLI).
    private var runtimePicker: some View {
        Picker("How It Runs", selection: optional(\.runtime)) {
            Text("Default [Model Configuration View a44f9f]").tag("")
            ForEach(page.runtimes, id: \.self) { Text(AssistantRuntime.title($0)).tag($0) }
        }
        .lineLimit(1)
        .accessibilityIdentifier("model-config-runtime")
    }

    private var pluginModelPicker: some View {
        let id = page.draft.provider ?? page.purpose?.effective.provider
        let models = page.providers.first { $0.id == id }?.models ?? []
        return Picker("Model [Model Configuration View 7986d5]", selection: optional(\.model)) {
            Text("Extension Default").tag("")
            ForEach(models) { Text($0.name ?? $0.id).tag($0.id) }
            if let model = page.draft.model, !models.contains(where: { $0.id == model }) {
                Text("\(model) (current) [Model Configuration View ebda83]").tag(model)
            }
        }
        .lineLimit(1)
    }

    private func optional(_ key: WritableKeyPath<ModelBinding, String?>) -> Binding<String> {
        Binding(get: { page.draft[keyPath: key] ?? "" }, set: { page.draft[keyPath: key] = $0.isEmpty ? nil : $0 })
    }

    private func reload() {
        if page.dirty { confirmReload = true } else { Task { await page.load(purposeID: purposeID) } }
    }
}

extension View {
    /// Model Settings over this page as a sheet: one purpose's editor (`purposeID`), or the categories (nil). A sheet avoids
    /// mixing value and view navigation in the stack below (the assistant's and tasks' details, the inbox). `owner`: whose
    /// (`ModelSettingsOwner`; the default's for what runs on it whichever assistant is current).
    func modelConfigurationSheet(isPresented: Binding<Bool>, purposeID: String?, owner: ModelSettingsOwner = .current) -> some View {
        modifier(ModelConfigurationSheet(showing: isPresented, purposeID: purposeID, owner: owner))
    }
}

private struct ModelConfigurationSheet: ViewModifier {
    @Binding var showing: Bool
    var purposeID: String?
    var owner: ModelSettingsOwner

    func body(content: Content) -> some View {
        content.sheet(isPresented: $showing) {
            NavigationStack {
                Group {
                    if let purposeID {
                        ModelPurposeEditorView(purposeID: purposeID, owner: owner)
                    } else {
                        ModelConfigurationView(showsAdvancedProviders: false, owner: owner)
                    }
                }
                .navigationDestination(for: ModelPurposeRoute.self) { ModelPurposeEditorView(purposeID: $0.id, owner: owner) }
                .pageToolbar {
                    SheetClose { showing = false }
                }
            }
        }
    }
}

/// A row that opens Model Settings (or one purpose's editor) as a sheet (`modelConfigurationSheet`).
struct ModelConfigurationLink: View {
    var title = String(localized: "Model Settings [Launcher Model Picker 8cbcf7]")
    var purposeID: String?
    var summary: String?
    /// Whose model settings the sheet edits (`ModelSettingsOwner`).
    var owner: ModelSettingsOwner = .current
    @State private var showing = false

    var body: some View {
        Button { showing = true } label: {
            SettingsIconValueRow(title, symbol: Theme.Icon.model, tint: Theme.accent) {
                Text(summary ?? String(localized: "Managed centrally")).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
            }
            .lineLimit(1)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("model-config-link")
        .modelConfigurationSheet(isPresented: $showing, purposeID: purposeID, owner: owner)
        #if DEBUG
        // `-showModelConfigSheet <purpose id>|all`: this sheet open, for screenshots.
        .task {
            guard let want = UserDefaults.standard.string(forKey: "showModelConfigSheet"), want == (purposeID ?? "all") else { return }
            try? await Task.sleep(for: .seconds(1))
            showing = true
        }
        #endif
    }
}
