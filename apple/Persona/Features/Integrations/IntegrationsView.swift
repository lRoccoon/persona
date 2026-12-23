#if os(iOS) && canImport(PersonaIntegrations)
import PersonaIntegrations
import PersonaWire
import SwiftUI

/// Unified GA Settings › Integrations page (#18024, #23381, #28870).
///
/// Consumes `PersonaIntegrations.IntegrationsStore` through the Settings-owned `IntegrationsHost` adapter:
/// - Negotiates `capabilities_catalog_v1` to render `/api/v1/assistant/capabilities` with server-driven open categories,
///   source filters, search, collapsible advanced built-in capabilities, and unified built-in module lifecycle controls.
/// - Seamlessly falls back to `/api/v1/assistant/integrations` (v1 projection) or legacy domain collections on older assistants.
struct IntegrationsView: View {
    @Environment(AppModel.self) private var model
    @Environment(IntegrationsHost.self) private var sharedHost: IntegrationsHost?
    @State private var fallbackHost = IntegrationsHost()
    @State private var selectedSource: IntegrationSourceFilter = .all
    @State private var selectedCategory: IntegrationCategoryID?
    @State private var selectedFilter: IntegrationCatalogFilter = .all
    @State private var searchQuery = ""
    @State private var isVisible = false

    private var host: IntegrationsHost { sharedHost ?? fallbackHost }

    private var syncKey: IntegrationsSyncKey {
        IntegrationsSyncKey.current(from: model)
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("IntegrationsView")
        #endif
        Group {
            if let store = host.store {
                IntegrationsCatalogContent(
                    store: store,
                    selectedSource: $selectedSource,
                    selectedCategory: $selectedCategory,
                    selectedFilter: $selectedFilter,
                    searchQuery: $searchQuery,
                    onSelectCapability: { item in
                        model.settingsPath.append(
                            IntegrationDetailRoute(
                                target: .capability(item.ref),
                                fallbackTitle: IntegrationsPresentation.displayTitle(for: item)
                            )
                        )
                    },
                    onSelectProjectedItem: { item in
                        model.settingsPath.append(
                            IntegrationDetailRoute(
                                target: .projection(item.ref),
                                fallbackTitle: item.name
                            )
                        )
                    }
                )
            } else if model.hub == nil {
                EmptyStateView(
                    symbol: Theme.Icon.integrations,
                    title: String(localized: "No Hub Connected [Integrations]"),
                    message: String(localized: "Connect a hub to view and manage integrations for this assistant. [Integrations]")
                )
            } else {
                ProgressView()
            }
        }
        .themedPage()
        .detailTitle(String(localized: "Integrations [Settings Entry]"))
        .navigationBarTitleDisplayMode(.inline)
        .task(id: syncKey) {
            await host.sync(model: model)
        }
        .onAppear {
            isVisible = true
            closeStaleDetailIfNeeded()
        }
        .onDisappear {
            isVisible = false
        }
        .onChange(of: syncKey.manager) { _, _ in
            selectedCategory = nil
            selectedSource = .all
            searchQuery = ""
        }
        .sheet(isPresented: editorSheetPresented) {
            if let store = host.store, let editor = store.viewState.editor {
                IntegrationEditorSheet(store: store, editor: editor) {
                    if let manager = store.viewState.manager {
                        await store.send(.refreshCatalog(manager))
                    }
                    if let capRef = store.viewState.capabilityDetail?.ref {
                        await store.send(.openCapabilityDetail(capRef))
                    } else if let detailRef = store.viewState.detail?.ref {
                        await store.send(.openDetail(detailRef))
                    }
                }
            }
        }
    }

    private func closeStaleDetailIfNeeded() {
        guard let store = host.store else { return }
        if let capRef = store.viewState.capabilityDetail?.ref {
            Task { await store.send(.closeCapabilityDetail(capRef)) }
        }
        if let detailRef = store.viewState.detail?.ref {
            Task { await store.send(.closeDetail(detailRef)) }
        }
    }

    private var editorSheetPresented: Binding<Bool> {
        Binding(
            get: { host.store?.viewState.editor != nil && isVisible },
            set: { presented in
                if !presented, let store = host.store, let ref = store.viewState.editor?.ref {
                    Task { await store.send(.closeEditor(ref)) }
                }
            }
        )
    }
}

/// Observes `IntegrationsStore.viewState` narrowly for the catalog list and caches derived filter projections (P4).
private struct IntegrationsCatalogContent: View {
    let store: IntegrationsStore
    @Binding var selectedSource: IntegrationSourceFilter
    @Binding var selectedCategory: IntegrationCategoryID?
    @Binding var selectedFilter: IntegrationCatalogFilter
    @Binding var searchQuery: String
    let onSelectCapability: (CapabilityCatalogItem) -> Void
    let onSelectProjectedItem: (IntegrationCatalogItem) -> Void

    @State private var capabilityResult = CapabilityFilteredResult()
    @State private var visibleCategories: [IntegrationCategoryMeta] = []
    @State private var categoryLabels: [IntegrationCategoryID: String] = [:]
    @State private var categoryIcons: [IntegrationCategoryID: String] = [:]
    @State private var sourceCounts = CapabilitySourceCounts()
    @State private var advancedExpanded = false
    @State private var filteredRows: [IntegrationCatalogItem] = []

    private var viewState: IntegrationsViewState { store.viewState }

    private var supportsSearch: Bool {
        if case .loaded(.capabilities) = viewState.catalog { return true }
        return false
    }

    var body: some View {
        let form = SettingsForm {
            switch viewState.catalog {
            case .idle, .loading:
                Section {
                    HStack(spacing: Theme.Space.m) {
                        ProgressView()
                        Text("Loading integrations… [Integrations]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                    .padding(.vertical, Theme.Space.s)
                }
            case .failed(let failure):
                Section {
                    IntegrationsErrorCard(
                        title: String(localized: "Couldn't Load Integrations [Integrations]"),
                        message: IntegrationsPresentation.failureMessage(failure),
                        retryID: "integrations-catalog-retry"
                    ) {
                        if let manager = viewState.manager {
                            Task { await store.send(.refreshCatalog(manager)) }
                        }
                    }
                }
            case .loaded(.capabilities):
                CapabilitiesCatalogSections(
                    result: capabilityResult,
                    visibleCategories: visibleCategories,
                    categoryLabels: categoryLabels,
                    categoryIcons: categoryIcons,
                    sourceCounts: sourceCounts,
                    selectedSource: $selectedSource,
                    selectedCategory: $selectedCategory,
                    searchQuery: $searchQuery,
                    advancedExpanded: $advancedExpanded,
                    onSelectCapability: onSelectCapability
                )
            case .loaded(.projection(let catalog)):
                IntegrationsProjectionSections(
                    catalog: catalog,
                    rows: filteredRows,
                    selectedFilter: $selectedFilter,
                    onRetry: {
                        if let manager = viewState.manager {
                            Task { await store.send(.refreshCatalog(manager)) }
                        }
                    },
                    onSelectItem: onSelectProjectedItem
                )
            case .loaded(.legacy(let legacy)):
                IntegrationsLegacySections(
                    legacy: legacy,
                    onRefresh: {
                        if let manager = viewState.manager {
                            Task { await store.send(.refreshCatalog(manager)) }
                        }
                    },
                    onOpenEditor: { ref in
                        Task { await store.send(.showEditor(ref)) }
                    }
                )
            }
        }
        .accessibilityIdentifier("integrations-list")
        .refreshable {
            if let manager = viewState.manager {
                await store.send(.refreshCatalog(manager))
            }
        }
        .onAppear(perform: updateDerivedRows)
        .onChange(of: viewState.catalog) { updateDerivedRows() }
        .onChange(of: selectedSource) { updateDerivedRows() }
        .onChange(of: selectedCategory) { updateDerivedRows() }
        .onChange(of: searchQuery) { updateDerivedRows() }
        .onChange(of: selectedFilter) { updateDerivedRows() }

        if supportsSearch {
            form.pageSearchable(
                text: $searchQuery,
                prompt: String(localized: "Search integrations, capabilities, or categories [Integrations]")
            )
        } else {
            form
        }
    }

    private func updateDerivedRows() {
        switch viewState.catalog {
        case .loaded(.capabilities(let catalog)):
            let categories = IntegrationsPresentation.visibleCategories(from: catalog.categories)
            visibleCategories = categories
            categoryLabels = Dictionary(
                catalog.categories.map { ($0.id, $0.label) },
                uniquingKeysWith: { first, _ in first }
            )
            categoryIcons = Dictionary(
                catalog.categories.compactMap { meta in meta.icon.map { (meta.id, $0) } },
                uniquingKeysWith: { first, _ in first }
            )
            sourceCounts = IntegrationsPresentation.capabilitySourceCounts(in: catalog.items)
            if let active = selectedCategory, !categories.contains(where: { $0.id == active }) {
                selectedCategory = nil
            }
            capabilityResult = IntegrationsPresentation.filteredCapabilities(
                from: catalog,
                source: selectedSource,
                category: selectedCategory,
                query: searchQuery
            )
            filteredRows = []
        case .loaded(.projection(let catalog)):
            filteredRows = IntegrationsPresentation.filteredItems(from: catalog, filter: selectedFilter)
            capabilityResult = CapabilityFilteredResult()
            visibleCategories = []
            categoryLabels = [:]
            categoryIcons = [:]
            sourceCounts = CapabilitySourceCounts()
        default:
            filteredRows = []
            capabilityResult = CapabilityFilteredResult()
            visibleCategories = []
            categoryLabels = [:]
            categoryIcons = [:]
            sourceCounts = CapabilitySourceCounts()
        }
    }
}

/// Unified `/api/v1/assistant/capabilities` catalog: source filter chips, server-driven open categories,
/// primary items, and bottom collapsible advanced built-in capabilities section.
private struct CapabilitiesCatalogSections: View {
    @Environment(AppModel.self) private var model
    let result: CapabilityFilteredResult
    let visibleCategories: [IntegrationCategoryMeta]
    let categoryLabels: [IntegrationCategoryID: String]
    let categoryIcons: [IntegrationCategoryID: String]
    let sourceCounts: CapabilitySourceCounts
    @Binding var selectedSource: IntegrationSourceFilter
    @Binding var selectedCategory: IntegrationCategoryID?
    @Binding var searchQuery: String
    @Binding var advancedExpanded: Bool
    let onSelectCapability: (CapabilityCatalogItem) -> Void

    private var hasActiveFilters: Bool {
        selectedSource != .all
            || selectedCategory != nil
            || !searchQuery.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private var sectionHeading: String {
        if let active = selectedCategory, let label = categoryLabels[active] {
            return label
        }
        return selectedSource.title
    }

    var body: some View {
        Section {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                CapabilitySourceFilterBar(counts: sourceCounts, selected: $selectedSource)
                if !visibleCategories.isEmpty {
                    CapabilityCategoryFilterBar(categories: visibleCategories, selected: $selectedCategory)
                }
            }
            .listRowInsets(EdgeInsets(top: Theme.Space.s, leading: Theme.Space.l, bottom: Theme.Space.s, trailing: Theme.Space.l))
        }

        if result.isEmpty {
            Section {
                if hasActiveFilters {
                    EmptyStateView(
                        symbol: Theme.Icon.search,
                        title: String(localized: "No matching capabilities [Integrations]"),
                        message: String(localized: "Try a different search term or reset your active filters. [Integrations]"),
                        action: (
                            title: String(localized: "Reset filters [Integrations]"),
                            run: {
                                selectedSource = .all
                                selectedCategory = nil
                                searchQuery = ""
                            }
                        )
                    )
                    .listRowBackground(Color.clear)
                } else {
                    EmptyStateView(
                        symbol: Theme.Icon.integrations,
                        title: String(localized: "No integrations yet [Integrations]"),
                        message: String(localized: "Browse the extension marketplace to connect chat channels, data sources, tools, or themes. [Integrations]")
                    )
                    .listRowBackground(Color.clear)
                }
            }
        } else {
            if !result.primary.isEmpty {
                Section {
                    ForEach(result.primary, id: \.ref) { item in
                        Button { onSelectCapability(item) } label: {
                            CapabilityCatalogRow(
                                item: item,
                                categoryLabels: categoryLabels,
                                categoryIcons: categoryIcons
                            )
                        }
                        .buttonStyle(.plain)
                        .accessibilityIdentifier("integration-row-\(item.ref.kind.rawValue)-\(item.ref.id.rawValue)")
                    }
                } header: {
                    SettingsHeading(sectionHeading)
                }
            }

            if !result.advancedBuiltins.isEmpty {
                Section {
                    DisclosureSection(isExpanded: $advancedExpanded) {
                        ForEach(result.advancedBuiltins, id: \.ref) { item in
                            Button { onSelectCapability(item) } label: {
                                CapabilityCatalogRow(
                                    item: item,
                                    categoryLabels: categoryLabels,
                                    categoryIcons: categoryIcons
                                )
                            }
                            .buttonStyle(.plain)
                            .accessibilityIdentifier("integration-row-\(item.ref.kind.rawValue)-\(item.ref.id.rawValue)")
                        }
                    } label: {
                        HStack(spacing: Theme.Space.m) {
                            IconTile(Theme.Icon.options, tint: Theme.accent)
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(String(localized: "Built-in system capabilities (\(result.advancedBuiltins.count)) [Integrations]"))
                                    .font(Theme.Font.bodyStrong)
                                    .foregroundStyle(.primary)
                                    .lineLimit(1)
                                Text("Diagnostics, speech providers, extra engines, and advanced built-in modules [Integrations]")
                                    .font(Theme.Font.label)
                                    .foregroundStyle(.secondary)
                                    .lineLimit(2)
                            }
                        }
                        .padding(.vertical, Theme.Space.xxs)
                        .accessibilityIdentifier("integrations-advanced-toggle")
                    }
                }
            }
        }

        IntegrationsShortcutsSection(model: model)
    }
}

/// Source/state filter strip (`All`, `Installed`, `Built-in`, and `Needs attention` when applicable).
private struct CapabilitySourceFilterBar: View {
    let counts: CapabilitySourceCounts
    @Binding var selected: IntegrationSourceFilter

    private var visibleFilters: [IntegrationSourceFilter] {
        var filters: [IntegrationSourceFilter] = [.all, .installed, .builtin]
        if counts.attention > 0 || selected == .attention {
            filters.append(.attention)
        }
        return filters
    }

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                ForEach(visibleFilters) { filter in
                    let isSelected = selected == filter
                    let count = counts.count(for: filter)
                    Button { selected = filter } label: {
                        HStack(spacing: Theme.Space.xs) {
                            if filter == .attention {
                                Circle()
                                    .fill(counts.hasDangerAttention ? Theme.danger : Theme.caution)
                                    .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                            }
                            Text(filter.title).font(Theme.Font.labelStrong).lineLimit(1)
                            Text(verbatim: "\(count)")
                                .font(Theme.Font.label.monospacedDigit())
                                .foregroundStyle(isSelected ? Theme.onSolid : .secondary)
                                .lineLimit(1)
                        }
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.vertical, Theme.Space.sm)
                        .foregroundStyle(isSelected ? Theme.onSolid : Color.primary)
                        .background(
                            Capsule().fill(isSelected ? Theme.accent : Theme.Fill.chip)
                        )
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("integrations-source-\(filter.id)")
                    .accessibilityAddTraits(isSelected ? .isSelected : [])
                    .accessibilityValue("\(count)")
                }
            }
        }
    }
}

/// Server-driven open category chips (zero-count categories hidden; unknown icons degrade to a generic SF Symbol).
private struct CapabilityCategoryFilterBar: View {
    let categories: [IntegrationCategoryMeta]
    @Binding var selected: IntegrationCategoryID?

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                if selected != nil {
                    Button { selected = nil } label: {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.clear)
                                .font(Theme.Font.label)
                            Text("All categories [Integrations Filter]")
                                .font(Theme.Font.labelStrong)
                                .lineLimit(1)
                        }
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.vertical, Theme.Space.sm)
                        .foregroundStyle(.secondary)
                        .background(Capsule().fill(Theme.Fill.chip))
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("integrations-category-clear")
                }

                ForEach(categories, id: \.id) { category in
                    let isSelected = selected == category.id
                    Button {
                        selected = isSelected ? nil : category.id
                    } label: {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(IntegrationsPresentation.categorySymbol(for: category.icon))
                                .font(Theme.Font.label)
                            Text(category.label)
                                .font(Theme.Font.labelStrong)
                                .lineLimit(1)
                            Text(verbatim: "\(category.count)")
                                .font(Theme.Font.label.monospacedDigit())
                                .foregroundStyle(isSelected ? Theme.onSolid : .secondary)
                                .lineLimit(1)
                        }
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.vertical, Theme.Space.sm)
                        .foregroundStyle(isSelected ? Theme.onSolid : Color.primary)
                        .background(
                            Capsule().fill(isSelected ? Theme.accent : Theme.Fill.chip)
                        )
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("integrations-category-\(category.id.rawValue)")
                    .accessibilityAddTraits(isSelected ? .isSelected : [])
                    .accessibilityValue("\(category.count)")
                }
            }
        }
    }
}

/// One unified capability row; `Equatable` so unrelated updates skip redraws (P6).
private struct CapabilityCatalogRow: View, Equatable {
    let item: CapabilityCatalogItem
    let categoryLabels: [IntegrationCategoryID: String]
    let categoryIcons: [IntegrationCategoryID: String]

    var body: some View {
        let title = IntegrationsPresentation.displayTitle(for: item)
        let status = IntegrationsPresentation.status(for: item.availability, ref: item.ref, moduleLifecycle: item.moduleLifecycle)
        let subtitle = IntegrationsPresentation.subtitle(for: item, categoryLabels: categoryLabels)
        let pendingRestart = item.moduleLifecycle?.compiled == true && item.moduleLifecycle?.restartRequired == true
        HStack(spacing: Theme.Space.m) {
            CapabilityMark(item: item, categoryIcons: categoryIcons)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(spacing: Theme.Space.xs) {
                    Text(title).font(Theme.Font.body).foregroundStyle(.primary).lineLimit(1)
                    if let origin = IntegrationsPresentation.originLabel(item.origin) {
                        Chip(text: origin, look: .neutral)
                    }
                    if pendingRestart {
                        Chip(
                            text: String(localized: "Restart pending [Integrations]"),
                            look: .tint(Theme.caution, text: Theme.cautionText)
                        )
                    }
                }
                if !subtitle.isEmpty {
                    Text(subtitle)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
            }
            Spacer(minLength: Theme.Space.s)
            HStack(spacing: Theme.Space.xs) {
                Circle()
                    .fill(status.tone.color)
                    .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                Text(status.text)
                    .font(Theme.Font.label)
                    .foregroundStyle(status.tone.textColor)
                    .lineLimit(1)
            }
            ThemedIcon(Theme.Icon.disclosure)
                .font(Theme.Font.label)
                .foregroundStyle(.tertiary)
        }
        .padding(.vertical, Theme.Space.xs)
        .contentShape(.rect)
    }
}

/// Brand mark or semantic icon tile for a unified capability item.
struct CapabilityMark: View, Equatable {
    let item: CapabilityCatalogItem
    let categoryIcons: [IntegrationCategoryID: String]

    var body: some View {
        if let brand = IntegrationsPresentation.brand(for: item.ref) {
            BrandMark(brand, side: Theme.Size.wellM)
        } else {
            IconTile(IntegrationsPresentation.symbol(for: item, categoryIcons: categoryIcons), tint: Theme.accent)
        }
    }
}

/// Legacy v1 projected catalog list (older Managers advertising `integrations_projection_v1` without `capabilities_catalog_v1`).
private struct IntegrationsProjectionSections: View {
    @Environment(AppModel.self) private var model
    let catalog: IntegrationCatalog
    let rows: [IntegrationCatalogItem]
    @Binding var selectedFilter: IntegrationCatalogFilter
    let onRetry: () -> Void
    let onSelectItem: (IntegrationCatalogItem) -> Void

    var body: some View {
        Section {
            IntegrationsFilterBar(counts: catalog.counts, selected: $selectedFilter)
                .listRowInsets(EdgeInsets(top: Theme.Space.s, leading: Theme.Space.l, bottom: Theme.Space.s, trailing: Theme.Space.l))
        }
        let failedSources = IntegrationsPresentation.sourceErrors(in: catalog.availability)
        if !failedSources.isEmpty {
            Section {
                IntegrationsPartialFailureBanner(
                    sources: failedSources,
                    onRetry: onRetry
                )
            }
        }
        Section {
            if rows.isEmpty {
                EmptyStateView(
                    symbol: Theme.Icon.integrations,
                    title: String(localized: "No Matching Integrations [Integrations]"),
                    message: String(localized: "No integrations match this category on the current assistant. [Integrations]")
                )
                .listRowBackground(Color.clear)
            } else {
                ForEach(rows, id: \.ref) { item in
                    Button { onSelectItem(item) } label: {
                        IntegrationCatalogRow(item: item)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("integration-row-\(item.ref.kind.rawValue)-\(item.ref.id.rawValue)")
                }
            }
        } header: {
            SettingsHeading(selectedFilter.title)
        }
        IntegrationsShortcutsSection(model: model)
    }
}

/// Legacy 3-bucket filter strip driven by authoritative server counts (`IntegrationCounts`).
private struct IntegrationsFilterBar: View {
    let counts: IntegrationCounts
    @Binding var selected: IntegrationCatalogFilter

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                ForEach(IntegrationCatalogFilter.allCases) { filter in
                    let isSelected = selected == filter
                    let count = filter.count(in: counts)
                    Button { selected = filter } label: {
                        HStack(spacing: Theme.Space.xs) {
                            Text(filter.title).font(Theme.Font.labelStrong).lineLimit(1)
                            Text(verbatim: "\(count)")
                                .font(Theme.Font.label.monospacedDigit())
                                .foregroundStyle(isSelected ? Theme.onSolid : .secondary)
                                .lineLimit(1)
                        }
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.vertical, Theme.Space.sm)
                        .foregroundStyle(isSelected ? Theme.onSolid : Color.primary)
                        .background(
                            Capsule().fill(isSelected ? Theme.accent : Theme.Fill.chip)
                        )
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("integrations-filter-\(filter.id)")
                    .accessibilityAddTraits(isSelected ? .isSelected : [])
                    .accessibilityValue("\(count)")
                }
            }
        }
    }
}

/// One projected integration row; `Equatable` so unrelated updates skip redraws (P6).
private struct IntegrationCatalogRow: View, Equatable {
    let item: IntegrationCatalogItem

    var body: some View {
        let status = IntegrationsPresentation.status(for: item.availability, ref: item.ref)
        let subtitle = IntegrationsPresentation.subtitle(for: item)
        HStack(spacing: Theme.Space.m) {
            IntegrationMark(item: item)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(spacing: Theme.Space.xs) {
                    Text(item.name).font(Theme.Font.body).foregroundStyle(.primary).lineLimit(1)
                    if let origin = IntegrationsPresentation.originLabel(item.origin) {
                        Chip(text: origin, look: .neutral)
                    }
                }
                if !subtitle.isEmpty {
                    Text(subtitle)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
                if let alert = item.subscriptionAlert {
                    let info = IntegrationsPresentation.subscriptionAlertText(alert)
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.error)
                            .font(Theme.Font.label)
                            .foregroundStyle(info.tone.textColor)
                        Text(info.detail)
                            .font(Theme.Font.label)
                            .foregroundStyle(info.tone.textColor)
                            .lineLimit(1)
                    }
                }
            }
            Spacer(minLength: Theme.Space.s)
            VStack(alignment: .trailing, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.xs) {
                    Circle()
                        .fill(status.tone.color)
                        .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                    Text(status.text)
                        .font(Theme.Font.label)
                        .foregroundStyle(status.tone.textColor)
                        .lineLimit(1)
                }
                if let alert = item.subscriptionAlert {
                    let info = IntegrationsPresentation.subscriptionAlertText(alert)
                    Chip(text: info.badge, look: .tint(info.tone.color, text: info.tone.textColor))
                }
            }
            ThemedIcon(Theme.Icon.disclosure)
                .font(Theme.Font.label)
                .foregroundStyle(.tertiary)
        }
        .padding(.vertical, Theme.Space.xs)
        .contentShape(.rect)
    }
}

/// Brand mark or semantic icon tile for a projected integration.
struct IntegrationMark: View, Equatable {
    let item: IntegrationCatalogItem

    var body: some View {
        if let brand = IntegrationsPresentation.brand(for: item.ref) {
            BrandMark(brand, side: Theme.Size.wellM)
        } else {
            IconTile(IntegrationsPresentation.symbol(for: item), tint: Theme.accent)
        }
    }
}

/// Seamless fallback when the selected assistant does not advertise `capabilities_catalog_v1` or `integrations_projection_v1`.
/// Preserves per-domain independent failures and opens existing domain pages or revision-checked editors.
private struct IntegrationsLegacySections: View {
    @Environment(AppModel.self) private var model
    let legacy: LegacyIntegrationsCatalog
    let onRefresh: () -> Void
    let onOpenEditor: (IntegrationRef) -> Void

    private static let domainOrder: [LegacyIntegrationDomain] = [.channels, .connectors, .subscriptions, .extensions]

    var body: some View {
        Section {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ThemedIcon(Theme.Icon.info)
                    .foregroundStyle(Theme.accent)
                Text("This assistant uses the classic integration domains. Open any category below to manage it. [Integrations Legacy]")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            }
            .padding(.vertical, Theme.Space.xs)
        }
        .accessibilityIdentifier("integrations-legacy-banner")

        ForEach(Self.domainOrder, id: \.self) { domain in
            let load = legacy.collections[domain] ?? .idle
            Section {
                NavigationLink(value: IntegrationsPresentation.legacyDomainPage(domain)) {
                    SettingsRow(
                        title: IntegrationsPresentation.legacyDomainTitle(domain),
                        symbol: IntegrationsPresentation.legacyDomainSymbol(domain),
                        tint: Theme.accent,
                        value: legacyCountLabel(load),
                        look: .oneLine
                    )
                }
                .accessibilityIdentifier("integrations-legacy-open-\(domain)")

                switch load {
                case .loaded(let rows):
                    ForEach(rows, id: \.id) { row in
                        let name = IntegrationsPresentation.legacyRowName(row)
                        let managerParam = model.settingsRoute(legacy.manager.rawValue)
                        HStack(spacing: Theme.Space.m) {
                            NavigationLink(value: IntegrationsPresentation.legacyRowDestination(domain, row: row, manager: managerParam)) {
                                Text(name).font(Theme.Font.body).lineLimit(1)
                            }
                            if domain == .channels || domain == .extensions {
                                let kind: IntegrationKind = domain == .channels ? .channel : .extension
                                let ref = IntegrationRef(manager: legacy.manager, kind: kind, id: row.id)
                                Button { onOpenEditor(ref) } label: {
                                    Text("Edit [Integrations]").font(Theme.Font.labelStrong).lineLimit(1)
                                }
                                .buttonStyle(.borderless)
                                .foregroundStyle(Theme.accent)
                                .accessibilityIdentifier("integrations-legacy-edit-\(kind.rawValue)-\(row.id.rawValue)")
                            }
                        }
                    }
                case .failed(let failure):
                    let domainTitle = IntegrationsPresentation.legacyDomainTitle(domain)
                    IntegrationsErrorCard(
                        title: String(localized: "Couldn't load \(domainTitle) [Integrations Legacy]"),
                        message: IntegrationsPresentation.failureMessage(failure),
                        retryID: "integrations-legacy-retry-\(domain)",
                        onRetry: onRefresh
                    )
                case .idle, .loading:
                    ProgressView()
                }
            } header: {
                SettingsHeading(IntegrationsPresentation.legacyDomainTitle(domain))
            }
        }
    }

    private func legacyCountLabel(_ load: IntegrationLoad<[LegacyIntegrationRow]>) -> String {
        switch load {
        case .loaded(let rows): "\(rows.count)"
        case .failed: String(localized: "Error [Integrations]")
        case .idle, .loading: ""
        }
    }
}

/// Secondary shortcuts for Extension Market and Inbox Data Flow when supported by the hub.
private struct IntegrationsShortcutsSection: View {
    let model: AppModel

    var body: some View {
        let hasMarket = model.hubFeatures.hasExtensionFeature("manager")
        let hasSources = model.hubFeatures.contains(SubscriptionsUI.sourcesFeature)
        if hasMarket || hasSources {
            Section {
                if hasMarket {
                    NavigationLink(value: SettingsPage.pluginMarket) {
                        SettingsRow(
                            title: String(localized: "Extension Market"),
                            symbol: Theme.Icon.pluginMarket,
                            tint: Theme.accent,
                            look: .oneLine
                        )
                    }
                    .accessibilityIdentifier("integrations-shortcut-market")
                }
                if hasSources {
                    NavigationLink(value: SettingsPage.sourcesGraph) {
                        SettingsRow(
                            title: String(localized: "Source Relationships"),
                            symbol: Theme.Icon.subscriptions,
                            tint: Theme.accent,
                            look: .oneLine
                        )
                    }
                    .accessibilityIdentifier("integrations-shortcut-flow")
                }
            } header: {
                SettingsHeading(String(localized: "Explore & Data Flow [Integrations]"))
            }
        }
    }
}

/// Reusable warning card when one or more integration sources failed while others loaded.
struct IntegrationsPartialFailureBanner: View {
    let sources: [String]
    let onRetry: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.error)
                    .foregroundStyle(Theme.caution)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(sources.joined(separator: " · "))
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(Theme.cautionText)
                    Text("Some sections couldn't be read. Loaded items remain available below. [Integrations]")
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
            }
            Button(action: onRetry) {
                Label { Text("Retry").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.retry) }
            }
            .themedButton()
            .accessibilityIdentifier("integrations-partial-retry")
        }
        .padding(.vertical, Theme.Space.xs)
    }
}

/// Reusable failure card with retry action.
struct IntegrationsErrorCard: View {
    let title: String
    let message: String
    let retryID: String
    let onRetry: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.error)
                    .foregroundStyle(Theme.danger)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title).font(Theme.Font.bodyStrong)
                    Text(message)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                }
            }
            Button(action: onRetry) {
                Label { Text("Retry").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.retry) }
            }
            .themedButton()
            .accessibilityIdentifier(retryID)
        }
        .padding(.vertical, Theme.Space.xs)
    }
}
#endif
