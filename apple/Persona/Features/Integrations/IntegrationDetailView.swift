#if os(iOS) && canImport(PersonaIntegrations)
import PersonaIntegrations
import SwiftUI

/// Destination target for `IntegrationDetailView`: unified capability detail or legacy v1 projected detail.
nonisolated enum IntegrationDetailTarget: Hashable, Sendable {
    case capability(CapabilityRef)
    case projection(IntegrationRef)
}

/// Value route pushing `IntegrationDetailView` on Settings' `NavigationStack(path:)`
/// so nested `NavigationLink(value: SettingsPage)` rows push onto the same outer path
/// in both compact and split layouts (#39425).
nonisolated struct IntegrationDetailRoute: Hashable, Sendable {
    var target: IntegrationDetailTarget
    var fallbackTitle: String
}

/// Shared sync identity for `IntegrationsView` and `IntegrationDetailDestinationView`.
struct IntegrationsSyncKey: Equatable {
    var scope: IntegrationsHubScope?
    var manager: IntegrationManagerID
    var managersRevision: Int

    @MainActor
    static func current(from model: AppModel) -> IntegrationsSyncKey {
        IntegrationsSyncKey(
            scope: IntegrationsHubScope.current(from: model),
            manager: IntegrationsHost.selectedManagerID(in: model),
            managersRevision: model.managersRevision
        )
    }
}

/// Value-routed host wrapper for `IntegrationDetailView` registered on `SettingsDestinations`.
struct IntegrationDetailDestinationView: View {
    @Environment(AppModel.self) private var model
    @Environment(IntegrationsHost.self) private var sharedHost: IntegrationsHost?
    @State private var fallbackHost = IntegrationsHost()
    let route: IntegrationDetailRoute

    private var host: IntegrationsHost { sharedHost ?? fallbackHost }

    private var syncKey: IntegrationsSyncKey {
        IntegrationsSyncKey.current(from: model)
    }

    var body: some View {
        Group {
            if let store = host.store {
                switch store.viewState.catalog {
                case .loaded:
                    IntegrationDetailView(store: store, target: route.target, fallbackTitle: route.fallbackTitle)
                case .failed(let failure):
                    SettingsForm {
                        Section {
                            IntegrationsErrorCard(
                                title: String(localized: "Couldn't Load Integrations [Integrations]"),
                                message: IntegrationsPresentation.failureMessage(failure),
                                retryID: "integration-detail-catalog-retry"
                            ) {
                                if let manager = store.viewState.manager {
                                    Task { await store.send(.refreshCatalog(manager)) }
                                }
                            }
                        }
                    }
                    .themedPage()
                    .detailTitle(route.fallbackTitle)
                    .navigationBarTitleDisplayMode(.inline)
                case .idle, .loading:
                    ProgressView()
                        .themedPage()
                        .detailTitle(route.fallbackTitle)
                        .navigationBarTitleDisplayMode(.inline)
                }
            } else if model.hub == nil {
                EmptyStateView(
                    symbol: Theme.Icon.integrations,
                    title: String(localized: "No Hub Connected [Integrations]"),
                    message: String(localized: "Connect a hub to view and manage integrations for this assistant. [Integrations]")
                )
                .themedPage()
                .detailTitle(route.fallbackTitle)
                .navigationBarTitleDisplayMode(.inline)
            } else {
                ProgressView()
                    .themedPage()
                    .detailTitle(route.fallbackTitle)
                    .navigationBarTitleDisplayMode(.inline)
            }
        }
        .task(id: syncKey) {
            await host.sync(model: model)
        }
    }
}

/// Unified Integration / Capability detail page driven by `IntegrationsStore.viewState`
/// (`docs/apple/integrations.md`, `docs/design/DESIGN_SYSTEM.md`, #28870).
struct IntegrationDetailView: View {
    @Environment(AppModel.self) private var model
    let store: IntegrationsStore
    let target: IntegrationDetailTarget
    let fallbackTitle: String

    init(store: IntegrationsStore, target: IntegrationDetailTarget, fallbackTitle: String) {
        self.store = store
        self.target = target
        self.fallbackTitle = fallbackTitle
    }

    init(store: IntegrationsStore, ref: IntegrationRef, fallbackTitle: String) {
        self.init(store: store, target: .projection(ref), fallbackTitle: fallbackTitle)
    }

    private var capabilityDetailState: CapabilityDetailState? {
        guard case .capability(let ref) = target,
              let current = store.viewState.capabilityDetail,
              current.ref == ref else { return nil }
        return current
    }

    private var projectionDetailState: IntegrationDetailState? {
        guard case .projection(let ref) = target,
              let current = store.viewState.detail,
              current.ref == ref else { return nil }
        return current
    }

    private var catalogCategories: [IntegrationCategoryMeta] {
        if case .loaded(.capabilities(let catalog)) = store.viewState.catalog {
            return catalog.categories
        }
        return []
    }

    private var title: String {
        switch target {
        case .capability:
            if case .loaded(let detail) = capabilityDetailState?.content {
                return IntegrationsPresentation.displayTitle(for: detail.item)
            }
        case .projection:
            if case .loaded(let detail) = projectionDetailState?.content {
                return detail.item.name
            }
        }
        return fallbackTitle
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("IntegrationDetailView")
        #endif
        SettingsForm {
            switch target {
            case .capability(let ref):
                capabilityBody(ref: ref)
            case .projection(let ref):
                projectionBody(ref: ref)
            }
        }
        .accessibilityIdentifier("integration-detail-list")
        .themedPage()
        .detailTitle(title)
        .navigationBarTitleDisplayMode(.inline)
        .task(id: target) {
            await loadTarget()
        }
        .refreshable {
            await loadTarget()
        }
        .sheet(isPresented: editorPresented) {
            if let editor = store.viewState.editor {
                IntegrationEditorSheet(store: store, editor: editor) {
                    await loadTarget()
                    if let manager = store.viewState.manager {
                        await store.send(.refreshCatalog(manager))
                    }
                }
            }
        }
    }

    @ViewBuilder
    private func capabilityBody(ref: CapabilityRef) -> some View {
        switch capabilityDetailState?.content {
        case .none, .idle, .loading:
            Section {
                HStack(spacing: Theme.Space.m) {
                    ProgressView()
                    Text("Loading details… [Integrations]")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
                .padding(.vertical, Theme.Space.s)
            }
        case .failed(let failure):
            Section {
                IntegrationsErrorCard(
                    title: String(localized: "Couldn't Load Details [Integrations]"),
                    message: IntegrationsPresentation.failureMessage(failure),
                    retryID: "integration-detail-retry"
                ) {
                    Task { await store.send(.openCapabilityDetail(ref)) }
                }
            }
        case .loaded(let detail):
            let categoryLabels = Dictionary(
                catalogCategories.map { ($0.id, $0.label) },
                uniquingKeysWith: { first, _ in first }
            )
            let categoryIcons = Dictionary(
                catalogCategories.compactMap { meta in meta.icon.map { (meta.id, $0) } },
                uniquingKeysWith: { first, _ in first }
            )
            let managerRoute = model.settingsRoute(ref.manager.rawValue)
            let assistantName = assistantDisplayName(for: ref.manager.rawValue)

            CapabilityDetailHeroSection(
                item: detail.item,
                categoryLabels: categoryLabels,
                categoryIcons: categoryIcons
            )

            if let lifecycle = detail.item.moduleLifecycle {
                CapabilityModuleLifecycleSection(
                    lifecycle: lifecycle,
                    actionState: matchingModuleAction(for: ref.manager, moduleID: lifecycle.moduleId),
                    assistantName: assistantName,
                    onToggle: { nextOn in
                        Task {
                            await store.send(.toggleBuiltInModule(
                                moduleID: lifecycle.moduleId,
                                enabled: nextOn,
                                targetRef: ref
                            ))
                            if let group = model.hub?.group {
                                await model.refreshManagerRoster(group)
                            }
                        }
                    },
                    onRestart: {
                        Task {
                            await store.send(.restartSelectedManager(
                                moduleID: lifecycle.moduleId,
                                targetRef: ref
                            ))
                            if let group = model.hub?.group {
                                await model.refreshManagerRoster(group)
                            }
                        }
                    }
                )
            }

            if detail.sections.isEmpty {
                if detail.item.moduleLifecycle == nil && detail.item.ref.kind != .extension {
                    Section {
                        Text("No additional settings are exposed for this integration. [Integrations]")
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                }
            } else {
                ForEach(detail.sections, id: \.stableKey) { section in
                    if let heading = IntegrationsPresentation.sectionTitle(section.kind) {
                        CapabilitySectionCard(
                            heading: heading,
                            section: section,
                            managerRoute: model.settingsRoute(section.ref.manager.rawValue),
                            onOpenEditor: { targetRef in
                                Task { await store.send(.showEditor(targetRef)) }
                            },
                            onRetry: {
                                Task { await store.send(.openCapabilityDetail(ref)) }
                            }
                        )
                    }
                }
            }

            CapabilityManagementLinksSection(
                detail: detail,
                managerRoute: managerRoute
            )

            if let contributions = detail.item.contributions, !contributions.isEmpty {
                CapabilityContributionsSection(
                    contributions: contributions,
                    inactive: IntegrationsPresentation.areContributionsInactive(for: detail.item)
                )
            }
        }
    }

    @ViewBuilder
    private func projectionBody(ref: IntegrationRef) -> some View {
        switch projectionDetailState?.content {
        case .none, .idle, .loading:
            Section {
                HStack(spacing: Theme.Space.m) {
                    ProgressView()
                    Text("Loading details… [Integrations]")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
                .padding(.vertical, Theme.Space.s)
            }
        case .failed(let failure):
            Section {
                IntegrationsErrorCard(
                    title: String(localized: "Couldn't Load Details [Integrations]"),
                    message: IntegrationsPresentation.failureMessage(failure),
                    retryID: "integration-detail-retry"
                ) {
                    Task { await store.send(.openDetail(ref)) }
                }
            }
        case .loaded(let detail):
            IntegrationDetailHeroSection(item: detail.item)
            let failedSources = IntegrationsPresentation.sourceErrors(in: detail.availability)
            if !failedSources.isEmpty {
                Section {
                    IntegrationsPartialFailureBanner(sources: failedSources) {
                        Task { await store.send(.openDetail(ref)) }
                    }
                }
            }
            if detail.sections.isEmpty {
                Section {
                    Text("No additional settings are exposed for this integration. [Integrations]")
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
            } else {
                ForEach(detail.sections, id: \.stableKey) { section in
                    if let heading = IntegrationsPresentation.sectionTitle(section.kind) {
                        IntegrationSectionCard(
                            heading: heading,
                            section: section,
                            managerRoute: model.settingsRoute(section.ref.manager.rawValue),
                            onOpenEditor: { targetRef in
                                Task { await store.send(.showEditor(targetRef)) }
                            },
                            onRetry: {
                                Task { await store.send(.openDetail(ref)) }
                            }
                        )
                    }
                }
            }
        }
    }

    private func loadTarget() async {
        switch target {
        case .capability(let ref):
            await store.send(.openCapabilityDetail(ref))
        case .projection(let ref):
            await store.send(.openDetail(ref))
        }
    }

    private func matchingModuleAction(
        for manager: CapabilityManagerID,
        moduleID: CapabilityModuleID
    ) -> ModuleLifecycleActionState? {
        guard let action = store.viewState.moduleAction,
              action.manager.rawValue == manager.rawValue,
              action.moduleID == moduleID else { return nil }
        return action
    }

    private func assistantDisplayName(for managerID: String) -> String {
        if let entry = model.managerRoster?.installed.first(where: { $0.id == managerID }),
           !entry.name.isEmpty {
            return entry.name
        }
        return managerID
    }

    private var editorPresented: Binding<Bool> {
        Binding(
            get: { store.viewState.editor != nil },
            set: { presented in
                if !presented, let activeRef = store.viewState.editor?.ref {
                    Task { await store.send(.closeEditor(activeRef)) }
                }
            }
        )
    }
}

private extension IntegrationSection {
    nonisolated var stableKey: String {
        "\(kind.rawValue)|\(ref.manager.rawValue)|\(ref.kind.rawValue)|\(ref.id.rawValue)"
    }
}

private extension CapabilitySection {
    nonisolated var stableKey: String {
        "\(kind.rawValue)|\(ref.manager.rawValue)|\(ref.kind.rawValue)|\(ref.id.rawValue)"
    }
}

// MARK: - Unified Capability Detail Sections

/// L1 Hero section for a unified capability item showing identity, real origin badge, live availability, description, and categories.
private struct CapabilityDetailHeroSection: View {
    let item: CapabilityCatalogItem
    let categoryLabels: [IntegrationCategoryID: String]
    let categoryIcons: [IntegrationCategoryID: String]

    var body: some View {
        let title = IntegrationsPresentation.displayTitle(for: item)
        let description = IntegrationsPresentation.displayDescription(for: item)
        let status = IntegrationsPresentation.status(for: item.availability, ref: item.ref, moduleLifecycle: item.moduleLifecycle)
        Section {
            HStack(spacing: Theme.Space.m) {
                CapabilityMark(item: item, categoryIcons: categoryIcons)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.xs) {
                        Text(title).font(Theme.Font.heading).lineLimit(2)
                        if let origin = IntegrationsPresentation.originLabel(item.origin) {
                            Chip(text: origin, look: .neutral)
                        }
                    }
                    HStack(spacing: Theme.Space.xs) {
                        Circle()
                            .fill(status.tone.color)
                            .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                        Text(status.text)
                            .font(Theme.Font.label)
                            .foregroundStyle(status.tone.textColor)
                    }
                }
                Spacer(minLength: Theme.Space.s)
            }
            .padding(.vertical, Theme.Space.xs)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("integration-detail-hero")

            if let description, !description.isEmpty {
                Text(description)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
            }

            if !item.categories.isEmpty {
                let labels = item.categories.map { categoryLabels[$0] ?? $0.rawValue }
                LabeledContent(String(localized: "Categories [Integrations]")) {
                    Text(labels.joined(separator: " · "))
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.trailing)
                }
            }

            if let issue = item.relationshipIssue, let text = IntegrationsPresentation.relationshipIssueText(issue) {
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.info)
                        .foregroundStyle(Theme.caution)
                    Text(text).font(Theme.Font.label).foregroundStyle(.secondary)
                }
                .accessibilityIdentifier("integration-detail-relationship-issue")
            }
        }
    }
}

/// Built-in module lifecycle control section: toggle (`PUT /api/v1/assistant/modules`),
/// immediate live feedback for `hot_reload: true`, restart prompt & action ONLY when `compiled && restart_required`,
/// and uncompiled read-only status when `compiled == false`.
private struct CapabilityModuleLifecycleSection: View {
    let lifecycle: CapabilityModuleLifecycle
    let actionState: ModuleLifecycleActionState?
    let assistantName: String
    let onToggle: (Bool) -> Void
    let onRestart: () -> Void

    @State private var confirmRestart = false

    private var isSaving: Bool { actionState?.phase == .saving }
    private var isRestarting: Bool { actionState?.phase == .restarting }
    private var isRestarted: Bool { actionState?.phase == .restarted }
    private var effectiveRestartRequired: Bool { lifecycle.compiled && lifecycle.restartRequired }

    private var statusBadge: (text: String, look: Chip.Look) {
        if !lifecycle.compiled {
            return (String(localized: "Not in build [Integrations]"), .neutral)
        }
        if effectiveRestartRequired {
            return (String(localized: "Restart pending [Integrations]"), .tint(Theme.caution, text: Theme.cautionText))
        }
        if lifecycle.loaded {
            return (String(localized: "Active [Integrations]"), .tint(Theme.positive, text: Theme.positive))
        }
        return (String(localized: "Turned off [Integrations]"), .neutral)
    }

    private var lifecycleHint: String {
        if !lifecycle.compiled {
            if let reason = lifecycle.reason?.rawValue.trimmingCharacters(in: .whitespacesAndNewlines), !reason.isEmpty {
                return reason
            }
            return String(localized: "This built-in capability is not included in the current assistant build. [Integrations]")
        }
        if effectiveRestartRequired {
            return lifecycle.enabled
                ? String(localized: "Saved as enabled. Restart \(assistantName) to turn this capability on. [Integrations]")
                : String(localized: "Saved as turned off. Restart \(assistantName) to finish turning this capability off. [Integrations]")
        }
        if !lifecycle.enabled {
            return lifecycle.hotReload
                ? String(localized: "Turned off on this assistant. Switch it on above to enable it right away. [Integrations]")
                : String(localized: "Turned off on this assistant. Switch it on above, then restart this assistant to activate it. [Integrations]")
        }
        if let reason = lifecycle.reason?.rawValue.trimmingCharacters(in: .whitespacesAndNewlines), !reason.isEmpty {
            return reason
        }
        return lifecycle.hotReload
            ? String(localized: "Changes take effect immediately without restarting this assistant. [Integrations]")
            : String(localized: "Turning this built-in capability on or off takes effect after restarting this assistant. [Integrations]")
    }

    var body: some View {
        Section {
            if lifecycle.compiled {
                Toggle(isOn: Binding(
                    get: { lifecycle.enabled },
                    set: { nextOn in
                        guard nextOn != lifecycle.enabled, !isSaving, !isRestarting else { return }
                        onToggle(nextOn)
                    }
                )) {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        HStack(spacing: Theme.Space.xs) {
                            Text("Built-in capability [Integrations]")
                                .font(Theme.Font.bodyStrong)
                            Chip(text: statusBadge.text, look: statusBadge.look)
                            if lifecycle.hotReload && !effectiveRestartRequired {
                                Chip(text: String(localized: "Applies live [Integrations]"), look: .neutral)
                            }
                        }
                        Text(lifecycleHint)
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                }
                .disabled(isSaving || isRestarting)
                .trailingProgress(isSaving)
                .accessibilityIdentifier("integration-module-toggle-\(lifecycle.moduleId.rawValue)")
            } else {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.xs) {
                        Text("Built-in capability [Integrations]")
                            .font(Theme.Font.bodyStrong)
                        Chip(text: statusBadge.text, look: statusBadge.look)
                    }
                    Text(lifecycleHint)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
                .padding(.vertical, Theme.Space.xxs)
                .accessibilityIdentifier("integration-module-uncompiled-\(lifecycle.moduleId.rawValue)")
            }

            if case .savedLive(let enabled) = actionState?.phase, !effectiveRestartRequired {
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.successFilled)
                        .foregroundStyle(Theme.positive)
                    Text(enabled
                         ? String(localized: "Enabled. Active immediately without restarting. [Integrations]")
                         : String(localized: "Turned off. Active immediately without restarting. [Integrations]"))
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.positive)
                }
                .accessibilityIdentifier("integration-module-live-notice")
            }

            if lifecycle.compiled && (effectiveRestartRequired || isRestarting || isRestarted) {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(isRestarted && !effectiveRestartRequired ? Theme.Icon.successFilled : Theme.Icon.retry)
                            .foregroundStyle(isRestarted && !effectiveRestartRequired ? Theme.positive : Theme.caution)
                        Text(String(localized: "Restart \(assistantName) [Integrations]"))
                            .font(Theme.Font.labelStrong)
                            .foregroundStyle(isRestarted && !effectiveRestartRequired ? Theme.positive : Theme.cautionText)
                    }

                    Text(restartBannerMessage)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)

                    if effectiveRestartRequired || isRestarting {
                        Button {
                            confirmRestart = true
                        } label: {
                            HStack(spacing: Theme.Space.xs) {
                                if isRestarting {
                                    ProgressView()
                                } else {
                                    ThemedIcon(Theme.Icon.retry)
                                }
                                Text(isRestarting
                                     ? String(localized: "Restarting… [Integrations]")
                                     : String(localized: "Restart Assistant [Integrations]"))
                                    .lineLimit(1)
                            }
                        }
                        .themedButton()
                        .disabled(isRestarting || isSaving)
                        .accessibilityIdentifier("integration-module-restart-button")
                    }
                }
                .padding(.vertical, Theme.Space.xs)
                .accessibilityIdentifier("integration-module-restart-banner")
            }

            if let failure = actionState?.failure {
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.error)
                        .foregroundStyle(Theme.danger)
                    Text(failureMessage(for: failure))
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.danger)
                        .textSelection(.enabled)
                }
                .accessibilityIdentifier("integration-module-error")
            }
        } header: {
            SettingsHeading(String(localized: "Management [Integrations]"))
        } footer: {
            if lifecycle.moduleId.rawValue == "office" {
                Text("Local Office command-line helpers are built into the binary and remain unaffected by this assistant switch. [Integrations]")
            }
        }
        .alert(
            String(localized: "Restart \(assistantName)? [Integrations]"),
            isPresented: $confirmRestart
        ) {
            Button(String(localized: "Restart Now [Integrations]"), role: .destructive) {
                onRestart()
            }
            Button(String(localized: "Cancel"), role: .cancel) {}
        } message: {
            Text(String(localized: "Restarting \(assistantName) will briefly disconnect this assistant while the updated built-in capabilities load. [Integrations]"))
        }
    }

    private var restartBannerMessage: String {
        if isRestarting {
            return String(localized: "Waiting for \(assistantName) to restart and reload capabilities… [Integrations]")
        }
        if isRestarted && !effectiveRestartRequired {
            return String(localized: "\(assistantName) has restarted and the new state is now active. [Integrations]")
        }
        return lifecycle.enabled
            ? String(localized: "Saved as enabled. Restart \(assistantName) to turn this capability on. [Integrations]")
            : String(localized: "Saved as turned off. Restart \(assistantName) to finish turning this capability off. [Integrations]")
    }

    private func failureMessage(for failure: IntegrationFailure) -> String {
        if case .http(status: 409, code: "restart_unsupported", message: nil) = failure {
            return String(localized: "This assistant can't be restarted from here. Restart it on its host machine to apply changes. [Integrations]")
        }
        if case .http(status: 409, code: _, message: nil) = failure {
            return String(localized: "Module settings changed elsewhere. Refreshed to the latest state. [Integrations]")
        }
        return IntegrationsPresentation.failureMessage(failure)
    }
}

/// Renders one `CapabilitySection` (`connection`, `routing`, `configuration`) with availability, edit affordance, and owning page link.
private struct CapabilitySectionCard: View {
    let heading: String
    let section: CapabilitySection
    let managerRoute: String?
    let onOpenEditor: (IntegrationRef) -> Void
    let onRetry: () -> Void

    var body: some View {
        let status = IntegrationsPresentation.status(for: section.availability, ref: section.ref)
        let readable = IntegrationsPresentation.isSectionReadable(section)
        let editable = IntegrationsPresentation.isSectionEditable(section)
        let legacyRef = section.ref.integrationRef

        Section {
            LabeledContent {
                HStack(spacing: Theme.Space.xs) {
                    Circle()
                        .fill(status.tone.color)
                        .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                    Text(status.text)
                        .font(Theme.Font.label)
                        .foregroundStyle(status.tone.textColor)
                        .lineLimit(1)
                }
            } label: {
                Label {
                    Text(section.ref.id.rawValue).lineLimit(1)
                } icon: {
                    ThemedIcon(IntegrationsPresentation.sectionSymbol(section.kind))
                }
            }

            if section.availability.reason == .readFailed {
                IntegrationsErrorCard(
                    title: String(localized: "Section Unavailable [Integrations]"),
                    message: String(localized: "Couldn't read this section right now. [Integrations]"),
                    retryID: "integration-section-retry-\(section.kind.rawValue)",
                    onRetry: onRetry
                )
            } else if section.availability.state == .moduleOff {
                Text("This module is turned off on the hub. [Integrations]")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            } else {
                if section.credentialsEdit == .readOnly {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.permissions)
                            .foregroundStyle(.secondary)
                        Text("Active credentials are file-managed on the hub. Service controls below follow this section's edit permissions. [Integrations]")
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                    .accessibilityIdentifier("integration-section-credentials-readonly")
                }

                if section.kind == .routing, section.ref.kind == .channel, readable {
                    if editable {
                        Button { onOpenEditor(legacyRef) } label: {
                            Label {
                                Text("Edit Channel Routing [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.edit)
                            }
                        }
                        .themedButton()
                        .accessibilityIdentifier("integration-edit-channel-\(section.ref.id.rawValue)")
                    } else {
                        Button { onOpenEditor(legacyRef) } label: {
                            Label {
                                Text("View Channel Routing [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.info)
                            }
                        }
                        .accessibilityIdentifier("integration-view-channel-\(section.ref.id.rawValue)")
                    }
                }

                if section.kind == .configuration, section.ref.kind == .extension, readable {
                    if editable {
                        Button { onOpenEditor(legacyRef) } label: {
                            Label {
                                Text("Edit Configuration [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.options)
                            }
                        }
                        .themedButton()
                        .accessibilityIdentifier("integration-edit-config-\(section.ref.id.rawValue)")
                    } else {
                        Button { onOpenEditor(legacyRef) } label: {
                            Label {
                                Text("View Configuration [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.info)
                            }
                        }
                        .accessibilityIdentifier("integration-view-config-\(section.ref.id.rawValue)")
                    }
                }

                if let page = IntegrationsPresentation.owningPage(for: section.ref, sectionKind: section.kind, manager: managerRoute) {
                    NavigationLink(value: page) {
                        Label {
                            Text(owningLinkTitle(for: section.kind)).lineLimit(1)
                        } icon: {
                            ThemedIcon(Theme.Icon.openExternal)
                        }
                    }
                    .accessibilityIdentifier("integration-section-open-\(section.kind.rawValue)")
                }
            }
        } header: {
            SettingsHeading(heading)
        } footer: {
            if section.edit == .readOnly || section.availability.state == .readOnly {
                Text("This section is read-only on this assistant. [Integrations]")
            }
        }
        .accessibilityIdentifier("integration-section-\(section.kind.rawValue)")
    }

    private func owningLinkTitle(for kind: CapabilitySectionKind) -> String {
        switch kind {
        case .connection: String(localized: "Manage Connection & Sign-In [Integrations]")
        case .routing: String(localized: "Open Full Channel Page [Integrations]")
        case .configuration: String(localized: "Open Full Extension Page [Integrations]")
        case .unknown: String(localized: "Open Settings [Integrations]")
        }
    }
}

/// Preserves owning extension management (credentials, permissions, uninstall) and built-in module domain settings links.
private struct CapabilityManagementLinksSection: View {
    let detail: CapabilityDetail
    let managerRoute: String?

    private var needsExtensionManagementLink: Bool {
        guard detail.item.ref.kind == .extension else { return false }
        let alreadyLinked = detail.sections.contains { section in
            section.ref.kind == .extension
                && section.ref.id == detail.item.ref.id
                && IntegrationsPresentation.isSectionReadable(section)
        }
        return !alreadyLinked
    }

    private var builtinDomainPage: SettingsPage? {
        guard detail.item.ref.kind == .builtinModule else { return nil }
        if let lifecycle = detail.item.moduleLifecycle, !lifecycle.loaded { return nil }
        return IntegrationsPresentation.owningPage(for: detail.item.ref, manager: managerRoute)
    }

    var body: some View {
        if needsExtensionManagementLink {
            Section {
                NavigationLink(value: SettingsPage.plugin(detail.item.ref.id.rawValue, manager: managerRoute)) {
                    Label {
                        Text("Open Extension Credentials & Management [Integrations]").lineLimit(1)
                    } icon: {
                        ThemedIcon(Theme.Icon.plugins)
                    }
                }
                .accessibilityIdentifier("integration-extension-management-link")
            }
        } else if let page = builtinDomainPage {
            Section {
                NavigationLink(value: page) {
                    Label {
                        Text("Open Settings [Integrations]").lineLimit(1)
                    } icon: {
                        ThemedIcon(Theme.Icon.openExternal)
                    }
                }
                .accessibilityIdentifier("integration-builtin-settings-link")
            }
        }
    }
}

/// Collapsed-by-default read-only declared feature contributions disclosure, clearly separating declared vs inactive state.
private struct CapabilityContributionsSection: View {
    let contributions: [CapabilityContribution]
    let inactive: Bool

    @State private var expanded = false

    private var totalItems: Int {
        contributions.reduce(0) { $0 + $1.count }
    }

    var body: some View {
        Section {
            DisclosureSection(isExpanded: $expanded) {
                Text(inactive
                     ? String(localized: "Declared in this capability's manifest. Currently inactive on this assistant — none of these items run until it is active. [Integrations]")
                     : String(localized: "Shows what this capability declares it provides. Live runtime availability and tool access depend on the assistant's current state and permissions. [Integrations]"))
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)

                ForEach(contributions, id: \.point) { entry in
                    let meta = IntegrationsPresentation.contributionDisplay(for: entry.point)
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        HStack(spacing: Theme.Space.s) {
                            ThemedIcon(meta.symbol)
                                .font(Theme.Font.label)
                                .foregroundStyle(.secondary)
                            Text(meta.label)
                                .font(Theme.Font.body)
                                .lineLimit(1)
                            Spacer(minLength: Theme.Space.s)
                            Chip(text: "\(entry.count)", look: .neutral)
                        }
                        if let names = entry.names, !names.isEmpty {
                            Text(names.joined(separator: " · "))
                                .font(Theme.Font.label)
                                .foregroundStyle(.secondary)
                                .textSelection(.enabled)
                        }
                    }
                    .padding(.vertical, Theme.Space.xxs)
                    .accessibilityIdentifier("integration-contribution-\(entry.point.rawValue)")
                }
            } label: {
                HStack(spacing: Theme.Space.m) {
                    IconTile(Theme.Icon.space, tint: Theme.accent)
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        HStack(spacing: Theme.Space.xs) {
                            Text("Declared capabilities [Integrations]")
                                .font(Theme.Font.bodyStrong)
                                .foregroundStyle(.primary)
                                .lineLimit(1)
                            Chip(
                                text: inactive
                                    ? String(localized: "Declared · Inactive [Integrations]")
                                    : String(localized: "Declared [Integrations]"),
                                look: inactive ? .neutral : .tint(Theme.accent, text: Theme.accent)
                            )
                        }
                        Text(String(localized: "\(totalItems) declared items across \(contributions.count) categories [Integrations]"))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                .padding(.vertical, Theme.Space.xxs)
                .accessibilityIdentifier("integration-contributions-toggle")
            }
        }
    }
}

// MARK: - Legacy v1 Projected Detail Sections

/// L1 Hero section showing identity, origin badge, live availability, and alerts.
private struct IntegrationDetailHeroSection: View {
    let item: IntegrationCatalogItem

    var body: some View {
        let status = IntegrationsPresentation.status(for: item.availability, ref: item.ref)
        Section {
            HStack(spacing: Theme.Space.m) {
                IntegrationMark(item: item)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.xs) {
                        Text(item.name).font(Theme.Font.heading).lineLimit(2)
                        if let origin = IntegrationsPresentation.originLabel(item.origin) {
                            Chip(text: origin, look: .neutral)
                        }
                    }
                    HStack(spacing: Theme.Space.xs) {
                        Circle()
                            .fill(status.tone.color)
                            .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                        Text(status.text)
                            .font(Theme.Font.label)
                            .foregroundStyle(status.tone.textColor)
                    }
                }
                Spacer(minLength: Theme.Space.s)
            }
            .padding(.vertical, Theme.Space.xs)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("integration-detail-hero")

            let capabilities = item.capabilities.compactMap(IntegrationsPresentation.capabilityLabel)
            if !capabilities.isEmpty {
                LabeledContent(String(localized: "Capabilities [Integrations]")) {
                    Text(capabilities.joined(separator: " · "))
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.trailing)
                }
            }

            if let alert = item.subscriptionAlert {
                let info = IntegrationsPresentation.subscriptionAlertText(alert)
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.error)
                        .foregroundStyle(info.tone.color)
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(info.badge).font(Theme.Font.labelStrong).foregroundStyle(info.tone.textColor)
                        Text(info.detail).font(Theme.Font.label).foregroundStyle(.secondary)
                    }
                }
                .accessibilityIdentifier("integration-detail-subscription-alert")
            }

            if let issue = item.relationshipIssue, let text = IntegrationsPresentation.relationshipIssueText(issue) {
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.info)
                        .foregroundStyle(Theme.caution)
                    Text(text).font(Theme.Font.label).foregroundStyle(.secondary)
                }
                .accessibilityIdentifier("integration-detail-relationship-issue")
            }
        }
    }
}

/// Renders one legacy server-described capability section with its availability, edit affordance and owning domain link.
private struct IntegrationSectionCard: View {
    let heading: String
    let section: IntegrationSection
    let managerRoute: String?
    let onOpenEditor: (IntegrationRef) -> Void
    let onRetry: () -> Void

    var body: some View {
        let status = IntegrationsPresentation.status(for: section.availability, ref: section.ref)
        let readable = IntegrationsPresentation.isSectionReadable(section)
        let editable = IntegrationsPresentation.isSectionEditable(section)
        Section {
            LabeledContent {
                HStack(spacing: Theme.Space.xs) {
                    Circle()
                        .fill(status.tone.color)
                        .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                    Text(status.text)
                        .font(Theme.Font.label)
                        .foregroundStyle(status.tone.textColor)
                        .lineLimit(1)
                }
            } label: {
                Label {
                    Text(section.ref.id.rawValue).lineLimit(1)
                } icon: {
                    ThemedIcon(IntegrationsPresentation.sectionSymbol(section.kind))
                }
            }

            if section.availability.reason == .readFailed {
                IntegrationsErrorCard(
                    title: String(localized: "Section Unavailable [Integrations]"),
                    message: String(localized: "Couldn't read this section right now. [Integrations]"),
                    retryID: "integration-section-retry-\(section.kind.rawValue)",
                    onRetry: onRetry
                )
            } else if section.availability.state == .moduleOff {
                Text("This module is turned off on the hub. [Integrations]")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            } else {
                if section.credentialsReadOnly == true {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.permissions)
                            .foregroundStyle(.secondary)
                        Text("Active credentials are file-managed on the hub. Service controls below follow this section's edit permissions. [Integrations]")
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                    .accessibilityIdentifier("integration-section-credentials-readonly")
                }

                if let groups = section.configurationGroups, !groups.isEmpty {
                    let labels = groups.compactMap(IntegrationsPresentation.configurationGroupTitle)
                    if !labels.isEmpty {
                        LabeledContent(String(localized: "Configuration Groups [Integrations]")) {
                            Text(labels.joined(separator: " · "))
                                .font(Theme.Font.label)
                                .foregroundStyle(.secondary)
                                .multilineTextAlignment(.trailing)
                        }
                    }
                }

                if section.kind == .conversationAndPush, section.ref.kind == .channel, readable {
                    if editable {
                        Button { onOpenEditor(section.ref) } label: {
                            Label {
                                Text("Edit Channel Routing [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.edit)
                            }
                        }
                        .themedButton()
                        .accessibilityIdentifier("integration-edit-channel-\(section.ref.id.rawValue)")
                    } else {
                        Button { onOpenEditor(section.ref) } label: {
                            Label {
                                Text("View Channel Routing [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.info)
                            }
                        }
                        .accessibilityIdentifier("integration-view-channel-\(section.ref.id.rawValue)")
                    }
                }

                if section.kind == .extensionConfiguration, section.ref.kind == .extension, readable {
                    if editable {
                        Button { onOpenEditor(section.ref) } label: {
                            Label {
                                Text("Edit Configuration [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.options)
                            }
                        }
                        .themedButton()
                        .accessibilityIdentifier("integration-edit-config-\(section.ref.id.rawValue)")
                    } else {
                        Button { onOpenEditor(section.ref) } label: {
                            Label {
                                Text("View Configuration [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.info)
                            }
                        }
                        .accessibilityIdentifier("integration-view-config-\(section.ref.id.rawValue)")
                    }
                }

                if let page = IntegrationsPresentation.owningPage(for: section.ref, sectionKind: section.kind, manager: managerRoute) {
                    NavigationLink(value: page) {
                        Label {
                            Text(owningLinkTitle(for: section.kind)).lineLimit(1)
                        } icon: {
                            ThemedIcon(Theme.Icon.openExternal)
                        }
                    }
                    .accessibilityIdentifier("integration-section-open-\(section.kind.rawValue)")
                }
            }
        } header: {
            SettingsHeading(heading)
        } footer: {
            if section.edit == .readOnly || section.availability.state == .readOnly {
                Text("This section is read-only on this assistant. [Integrations]")
            }
        }
        .accessibilityIdentifier("integration-section-\(section.kind.rawValue)")
    }

    private func owningLinkTitle(for kind: IntegrationSectionKind) -> String {
        switch kind {
        case .connection: String(localized: "Manage Connection & Sign-In [Integrations]")
        case .conversationAndPush: String(localized: "Open Full Channel Page [Integrations]")
        case .inboxAndSync: String(localized: "Open Inbox & Sync Settings [Integrations]")
        case .externalSources: String(localized: "Open Subscriptions & Sources [Integrations]")
        case .extensionConfiguration: String(localized: "Open Full Extension Page [Integrations]")
        case .informationAccess: String(localized: "Manage Information Access [Integrations]")
        case .lifecycle: String(localized: "Manage Updates & Lifecycle [Integrations]")
        case .unknown: String(localized: "Open Settings [Integrations]")
        }
    }
}
#endif
