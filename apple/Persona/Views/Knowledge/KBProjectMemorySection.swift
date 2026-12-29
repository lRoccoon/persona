#if os(iOS)
import BeautifulUI
import SwiftUI
import PersonaWire

nonisolated struct KBProjectMemoryPolicy: Sendable {
    var treatsNotFoundAsRetired = true
    var removesRowOnNotFound = true
    var readsFreshAfterNotFound = true
    var queuesRefreshDuringRetire = true
    var retainsSnapshotOnRefreshFailure = true
    var separatesRetireFromLoadGeneration = true
    var resetsRetireOnScopeChange = true
    var respectsLoadGeneration = true
    var searchMatchesCaseInsensitively = true
    var gatesRefreshByVisibility = true
    var appliesPendingRefreshWhenVisible = true
    var coalescesLoads = true
    var queuesTrailingLoad = true
}

/// Whether a project page is in front (its navigation page is mounted, its tab is picked and the scene is active),
/// plus the one refresh a hidden page remembers to read when it becomes visible again.
nonisolated struct KBProjectRefreshGate: Equatable, Sendable {
    static let initial = KBProjectRefreshGate()
    var mounted = false
    var tabActive = true
    var sceneActive = true
    private(set) var pending = false
    private(set) var everVisible = false

    var isVisible: Bool { mounted && tabActive && sceneActive }

    /// Applies a visibility change. Returns true when the page just became visible with a recorded refresh to read.
    mutating func update(
        mounted: Bool? = nil,
        tabActive: Bool? = nil,
        sceneActive: Bool? = nil,
        appliesPending: Bool = true
    ) -> Bool {
        let wasVisible = isVisible
        if let mounted { self.mounted = mounted }
        if let tabActive { self.tabActive = tabActive }
        if let sceneActive { self.sceneActive = sceneActive }
        let nowVisible = isVisible
        if nowVisible { everVisible = true }
        guard nowVisible, !wasVisible, pending, appliesPending else { return false }
        pending = false
        return true
    }

    /// Records a refresh source (pull, Hello, foreground). Returns true when a read should run now;
    /// a hidden page only remembers it for its next visible moment.
    mutating func request(gated: Bool = true) -> Bool {
        if gated && !isVisible {
            pending = true
            return false
        }
        pending = false
        return true
    }

    mutating func clearPending() {
        pending = false
    }
}

nonisolated struct KBProjectVisibilitySnapshot: Equatable, Sendable {
    var mounted: Bool
    var tabActive: Bool
    var sceneActive: Bool
}

nonisolated enum KBProjectMemoryCancelTarget: Sendable {
    case search
    case filters
}

nonisolated struct KBProjectMemoryFilterOption: Identifiable, Equatable, Sendable {
    let id: String
    let count: Int
}

/// Project memory section on a Knowledge Base project page (#33599, #44155), aligned with Web and Android.
/// It stays hidden on old hubs whose GET route is absent; load failures stay visible with a retry action.
@MainActor
@Observable
final class KBProjectMemoryModel {
    enum Phase: Equatable {
        case loading
        case ready
        case error
        case unavailable
    }

    nonisolated static let shownLimit = 5
    nonisolated static let reasonLimit = 500
    nonisolated static let filterTypes = ["all", "decision", "outcome", "pitfall"]

    private let policy: KBProjectMemoryPolicy

    private(set) var phase: Phase = .loading
    private(set) var entries: [KBProjectMemoryEntry] = [] {
        didSet { updateShownEntries() }
    }
    var showAll = false {
        didSet { updateShownEntries() }
    }
    private(set) var typeFilter = "all" {
        didSet { updateShownEntries() }
    }
    var query = "" {
        didSet { updateShownEntries() }
    }
    private(set) var shownEntries: [KBProjectMemoryEntry] = []
    private(set) var loadError: String?
    private(set) var refreshError: String?
    private(set) var retiring: KBProjectMemoryEntry?
    var reason = ""
    private(set) var retireBusy = false
    private(set) var retireError: String?
    private(set) var selected: KBProjectMemoryEntry?
    private(set) var lastReadID: String?

    private var loadGeneration = 0
    private var retireToken = 0
    private var loadToken = 0
    private var activeLoadToken: Int?
    private var trailingLoad = false
    private var gate: KBProjectRefreshGate = .initial
    private var hasLoadedScope = false
    private var projectID = ""
    private var api: APIClient?

    init(policy: KBProjectMemoryPolicy = KBProjectMemoryPolicy()) {
        self.policy = policy
    }

    var reasonCount: Int { reason.unicodeScalars.count }
    var reasonOverLimit: Bool { reasonCount > Self.reasonLimit }
    var canConfirmRetire: Bool {
        retiring != nil && !retireBusy && !reasonOverLimit
    }

    var isVisible: Bool {
        switch phase {
        case .unavailable:
            return false
        case .loading, .ready, .error:
            return true
        }
    }

    var hasNoResults: Bool {
        showAll && !entries.isEmpty && shownEntries.isEmpty
    }

    var filterOptions: [KBProjectMemoryFilterOption] {
        Self.filterOptions(for: entries)
    }

    /// First read for a scope (page appearance or a new project); returning to the same scope reads through visibility.
    func activate(projectID: String, api: APIClient?) async {
        let sameScope = isSameScope(projectID: projectID, api: api)
        if sameScope {
            self.projectID = projectID
            self.api = api
            if hasLoadedScope || activeLoadToken != nil { return }
        }
        await load(projectID: projectID, api: api)
    }

    /// A refresh source (pull, Hello, foreground): a hidden page only records it for its next visible moment.
    func requestRefresh(projectID: String, api: APIClient?) async {
        let sameScope = isSameScope(projectID: projectID, api: api)
        if sameScope {
            self.projectID = projectID
            self.api = api
        } else {
            resetScope(projectID: projectID, api: api)
        }
        guard api != nil else { return }
        guard gate.request(gated: policy.gatesRefreshByVisibility) else { return }
        await load(projectID: projectID, api: api)
    }

    /// Navigation page appearance, picked tab and active scene; coming back reads once and catches up a hidden refresh.
    func updateVisibility(mounted: Bool? = nil, tabActive: Bool? = nil, sceneActive: Bool? = nil) async {
        let wasVisible = gate.isVisible
        let wasEverVisible = gate.everVisible
        let catchUp = gate.update(
            mounted: mounted,
            tabActive: tabActive,
            sceneActive: sceneActive,
            appliesPending: policy.appliesPendingRefreshWhenVisible
        )
        let becameVisible = gate.isVisible && !wasVisible
        guard becameVisible, let api, !projectID.isEmpty else { return }
        guard catchUp || wasEverVisible else { return }
        await load(projectID: projectID, api: api)
    }

    func load(projectID: String, api: APIClient?) async {
        let sameScope = isSameScope(projectID: projectID, api: api)
        if sameScope {
            self.projectID = projectID
            self.api = api
        } else {
            resetScope(projectID: projectID, api: api)
        }
        guard let api else { return }
        gate.clearPending()

        if retireBusy && sameScope {
            loadGeneration += 1
            if policy.queuesRefreshDuringRetire {
                trailingLoad = true
            }
            return
        }

        if activeLoadToken != nil && sameScope && policy.coalescesLoads {
            if policy.queuesTrailingLoad {
                trailingLoad = true
            }
            return
        }
        await performLoad(projectID: projectID, api: api)
    }

    func retry() async {
        await load(projectID: projectID, api: api)
    }

    func toggleExpanded() {
        showAll.toggle()
        typeFilter = "all"
        query = ""
    }

    func setTypeFilter(_ value: String) {
        typeFilter = Self.filterTypes.contains(value) ? value : "all"
    }

    func setQuery(_ value: String) {
        query = value
    }

    func cancel(_ target: KBProjectMemoryCancelTarget) {
        switch target {
        case .search:
            query = ""
        case .filters:
            typeFilter = "all"
            query = ""
        }
    }

    func expand(_ entry: KBProjectMemoryEntry) {
        guard !retireBusy, let fresh = entries.first(where: { $0.id == entry.id }) else { return }
        selected = fresh
        lastReadID = fresh.id
    }

    func close() {
        guard !retireBusy else { return }
        selected = nil
    }

    func confirm(_ entry: KBProjectMemoryEntry) {
        guard !retireBusy else { return }
        retiring = entry
        reason = ""
        retireError = nil
    }

    func cancelRetire() {
        guard !retireBusy else { return }
        retiring = nil
        reason = ""
        retireError = nil
    }

    func confirm() async {
        guard let target = retiring, !retireBusy, !reasonOverLimit else { return }
        guard let api, !projectID.isEmpty else { return }

        let token = nextRetireToken()
        retireBusy = true
        retireError = nil
        refreshError = nil
        loadGeneration += 1
        let generationAtStart = loadGeneration

        let snapshot = entries
        entries.removeAll { $0.id == target.id }

        var generationChanged = false

        do {
            let response = try await api.kbRetireProjectMemory(
                projectID: projectID,
                recordID: target.id,
                reason: reason
            )
            guard token == retireToken else { return }
            generationChanged = loadGeneration != generationAtStart
            entries = (response.records ?? []).map(Self.entry)
            phase = .ready
            loadError = nil
            refreshError = nil
            retiring = nil
            reason = ""
            retireError = nil
            if entries.isEmpty {
                showAll = false
                typeFilter = "all"
                query = ""
            }
            reconcileAfterRetire(targetID: target.id)
        } catch {
            guard token == retireToken else { return }
            generationChanged = loadGeneration != generationAtStart
            if Self.isGone(error), policy.treatsNotFoundAsRetired {
                if !policy.removesRowOnNotFound {
                    entries = snapshot
                    reconcileAfterLoad()
                }
                phase = .ready
                loadError = nil
                refreshError = nil
                retiring = nil
                reason = ""
                retireError = nil
                if entries.isEmpty {
                    showAll = false
                    typeFilter = "all"
                    query = ""
                }
                reconcileAfterRetire(targetID: target.id)
                if policy.readsFreshAfterNotFound {
                    trailingLoad = true
                }
            } else {
                entries = snapshot
                reconcileAfterLoad()
                retireError = Self.retireErrorMessage(error)
            }
        }

        if !policy.separatesRetireFromLoadGeneration, generationChanged {
            return
        }
        await settleRetire(token: token)
    }

    private func performLoad(projectID: String, api: APIClient) async {
        loadToken += 1
        let token = loadToken
        activeLoadToken = token
        defer {
            if activeLoadToken == token { activeLoadToken = nil }
        }

        while true {
            trailingLoad = false
            loadGeneration += 1
            let generation = loadGeneration
            if phase != .ready {
                phase = .loading
            }

            do {
                let list = try await api.kbProjectMemory(projectID)
                if Task.isCancelled { return }
                if policy.respectsLoadGeneration && generation != loadGeneration {
                    if retireBusy || activeLoadToken != token { return }
                    if policy.queuesTrailingLoad && trailingLoad { continue }
                    return
                }
                hasLoadedScope = true
                applyLoaded(list.records)
            } catch {
                if Task.isCancelled || Self.isCancellation(error) { return }
                if policy.respectsLoadGeneration && generation != loadGeneration {
                    if retireBusy || activeLoadToken != token { return }
                    if policy.queuesTrailingLoad && trailingLoad { continue }
                    return
                }
                hasLoadedScope = true
                handleLoadError(error)
            }

            guard policy.queuesTrailingLoad, trailingLoad, !retireBusy else { return }
        }
    }

    private func applyLoaded(_ records: [KBProjectMemoryRecord]) {
        entries = records.map(Self.entry)
        phase = .ready
        loadError = nil
        refreshError = nil
        if entries.isEmpty {
            showAll = false
            typeFilter = "all"
            query = ""
        }
        reconcileAfterLoad()
    }

    private func handleLoadError(_ error: Error) {
        if Self.isUnavailable(error), phase != .ready {
            phase = .unavailable
            entries = []
            loadError = nil
            refreshError = nil
            selected = nil
            lastReadID = nil
        } else if phase == .ready {
            if policy.retainsSnapshotOnRefreshFailure {
                refreshError = Self.loadErrorMessage(error)
            } else {
                entries = []
                phase = .error
                loadError = Self.loadErrorMessage(error)
                refreshError = nil
                selected = nil
                lastReadID = nil
            }
        } else {
            phase = .error
            loadError = Self.loadErrorMessage(error)
            refreshError = nil
        }
    }

    private func settleRetire(token: Int) async {
        guard token == retireToken else { return }
        retireBusy = false
        let queued = trailingLoad
        trailingLoad = false
        guard queued, let api else { return }
        await performLoad(projectID: projectID, api: api)
    }

    private func isSameScope(projectID: String, api: APIClient?) -> Bool {
        guard projectID == self.projectID else { return false }
        switch (api, self.api) {
        case let (new?, old?):
            return new.sameSettingsScope(as: old)
        case (nil, nil):
            return true
        default:
            return false
        }
    }

    private func resetScope(projectID: String, api: APIClient?) {
        self.projectID = projectID
        self.api = api
        loadGeneration += 1
        retireToken += 1
        if policy.resetsRetireOnScopeChange {
            retireBusy = false
            retiring = nil
            reason = ""
            retireError = nil
        }
        activeLoadToken = nil
        trailingLoad = false
        hasLoadedScope = false
        gate.clearPending()
        refreshError = nil
        loadError = nil
        entries = []
        phase = .loading
        showAll = false
        typeFilter = "all"
        query = ""
        selected = nil
        lastReadID = nil
    }

    private func reconcileAfterLoad() {
        if let current = selected {
            if let fresh = entries.first(where: { $0.id == current.id }) {
                selected = fresh
            } else {
                selected = nil
            }
        }
        if let lastReadID, !entries.contains(where: { $0.id == lastReadID }) {
            self.lastReadID = nil
        }
    }

    private func reconcileAfterRetire(targetID: String) {
        if let current = selected {
            if current.id == targetID {
                selected = nil
            } else if let fresh = entries.first(where: { $0.id == current.id }) {
                selected = fresh
            } else {
                selected = nil
            }
        }
        if let lastReadID {
            if lastReadID == targetID || !entries.contains(where: { $0.id == lastReadID }) {
                self.lastReadID = nil
            }
        }
    }

    private func nextRetireToken() -> Int {
        retireToken += 1
        return retireToken
    }

    private func updateShownEntries() {
        if !showAll {
            shownEntries = Array(entries.prefix(Self.shownLimit))
            return
        }
        let tokens = Self.searchTokens(query, caseInsensitive: policy.searchMatchesCaseInsensitively)
        shownEntries = entries.filter { entry in
            Self.matches(
                entry,
                typeFilter: typeFilter,
                tokens: tokens,
                caseInsensitive: policy.searchMatchesCaseInsensitively
            )
        }
    }

    private static func entry(_ record: KBProjectMemoryRecord) -> KBProjectMemoryEntry {
        KBProjectMemoryEntry(record: record, dateText: dateText(record.recordedAt))
    }

    nonisolated static func filterOptions(for entries: [KBProjectMemoryEntry]) -> [KBProjectMemoryFilterOption] {
        let counts = typeCounts(entries)
        return filterTypes.map { KBProjectMemoryFilterOption(id: $0, count: counts[$0] ?? 0) }
    }

    nonisolated static func typeCounts(_ entries: [KBProjectMemoryEntry]) -> [String: Int] {
        var counts = ["all": entries.count, "decision": 0, "outcome": 0, "pitfall": 0]
        for entry in entries {
            switch entry.type {
            case "decision":
                counts["decision", default: 0] += 1
            case "outcome":
                counts["outcome", default: 0] += 1
            case "pitfall":
                counts["pitfall", default: 0] += 1
            default:
                break
            }
        }
        return counts
    }

    nonisolated static func filterLabel(_ id: String) -> String {
        switch id {
        case "decision", "outcome", "pitfall":
            return kindLabel(id)
        default:
            return String(localized: "All")
        }
    }

    nonisolated static func searchTokens(_ query: String, caseInsensitive: Bool = true) -> [String] {
        let trimmed = query.trimmingCharacters(in: .whitespacesAndNewlines)
        let normalized = caseInsensitive ? trimmed.lowercased() : trimmed
        return normalized.split(whereSeparator: { $0.isWhitespace }).map(String.init)
    }

    nonisolated static func matches(
        _ entry: KBProjectMemoryEntry,
        typeFilter: String,
        tokens: [String],
        caseInsensitive: Bool = true
    ) -> Bool {
        guard typeFilter == "all" || entry.type == typeFilter else { return false }
        let text = caseInsensitive ? entry.text.lowercased() : entry.text
        return tokens.allSatisfy { text.contains($0) }
    }

    nonisolated static func isGone(_ error: Error) -> Bool {
        guard let apiError = error as? APIError else { return false }
        return apiError.status == 404
    }

    nonisolated static func isCancellation(_ error: Error) -> Bool {
        if error is CancellationError { return true }
        if let url = error as? URLError, url.code == .cancelled { return true }
        return false
    }

    nonisolated static func isUnavailable(_ error: Error) -> Bool {
        guard let apiError = error as? APIError else { return false }
        return [404, 405, 501].contains(apiError.status)
    }

    nonisolated static func loadErrorMessage(_ error: Error) -> String {
        if let apiError = error as? APIError {
            switch apiError.status {
            case 401:
                return String(localized: "Your pairing expired. Connect to the Persona server again.")
            case 403:
                return String(localized: "You don't have access to this project's memory.")
            case 500..<600:
                return String(localized: "The service couldn't load project memory. Try again later.")
            default:
                break
            }
        }
        if error is URLError {
            return String(localized: "Network problem. Check your connection and try again.")
        }
        return String(localized: "Couldn't load project memory. Try again.")
    }

    nonisolated static func retireErrorMessage(_ error: Error) -> String {
        if let apiError = error as? APIError {
            switch apiError.status {
            case 401:
                return String(localized: "Your pairing expired. Connect to the Persona server again.")
            case 403:
                return String(localized: "You don't have permission to retire this memory.")
            case 500..<600:
                return String(localized: "The service couldn't retire this memory. Try again later.")
            default:
                break
            }
        }
        if error is URLError {
            return String(localized: "Couldn't retire this memory. Check your connection and try again.")
        }
        return String(localized: "Couldn't retire this memory. Try again.")
    }

    nonisolated static func kindLabel(_ type: String) -> String {
        switch type {
        case "outcome":
            return String(localized: "Outcome [Project Memory]")
        case "decision":
            return String(localized: "Decision [Project Memory]")
        case "pitfall":
            return String(localized: "Pitfall [Project Memory]")
        default:
            return String(localized: "Memory [Project Memory]")
        }
    }

    nonisolated static func kindTint(_ type: String) -> Color? {
        switch type {
        case "pitfall":
            return Theme.needsYou
        case "outcome", "decision":
            return Theme.accent
        default:
            return nil
        }
    }

    static func dateText(_ raw: String?) -> String {
        // The hub writes Go RFC3339Nano (up to nine fraction digits); the shared parser handles every precision
        // and falls back to the same formatters as before.
        guard let raw, let date = JSON.parseDate(raw) else { return "" }
        return date.formatted(date: .abbreviated, time: .omitted)
    }
}

nonisolated struct KBProjectMemoryEntry: Identifiable, Hashable, Sendable {
    let record: KBProjectMemoryRecord
    let dateText: String

    var id: String { record.id }
    var type: String { record.type }
    var text: String { record.text }
}

struct KBProjectMemorySection: View {
    @Environment(AppModel.self) private var appModel
    @Environment(\.knowledgeSettingsAPI) private var inheritedAPI
    let projectID: String
    var refreshToken: Int = 0
    var pageMounted: Bool = true
    var tabActive: Bool = true
    var sceneActive: Bool = true

    @State private var model = KBProjectMemoryModel()

    private var visibility: KBProjectVisibilitySnapshot {
        KBProjectVisibilitySnapshot(mounted: pageMounted, tabActive: tabActive, sceneActive: sceneActive)
    }

    private var api: APIClient? {
        inheritedAPI ?? appModel.api?.currentAssistantSettings()
    }

    private var retireBinding: Binding<KBProjectMemoryEntry?> {
        Binding(
            get: { model.selected == nil ? model.retiring : nil },
            set: { newValue in
                if newValue == nil {
                    model.cancelRetire()
                }
            }
        )
    }

    private var readerBinding: Binding<KBProjectMemoryEntry?> {
        Binding(
            get: { model.selected },
            set: { newValue in
                if let newValue {
                    model.expand(newValue)
                } else {
                    model.close()
                }
            }
        )
    }

    var body: some View {
        Group {
            if model.isVisible {
                section
            }
        }
        .task(id: projectID) {
            await model.activate(projectID: projectID, api: api)
        }
        .onChange(of: refreshToken) { _, _ in
            Task { await model.requestRefresh(projectID: projectID, api: api) }
        }
        .onChange(of: visibility, initial: true) { _, now in
            Task {
                await model.updateVisibility(
                    mounted: now.mounted,
                    tabActive: now.tabActive,
                    sceneActive: now.sceneActive
                )
            }
        }
        .sheet(item: retireBinding) { _ in
            KBProjectMemoryRetireSheet(model: model)
        }
        .fullScreenCover(item: readerBinding) { _ in
            KBProjectMemoryReader(model: model)
        }
    }

    private var section: some View {
        Section {
            if model.phase == .loading {
                ProgressView()
                    .padding(.vertical, Theme.Space.sm)
            } else if model.phase == .error {
                errorView(model.loadError ?? KBProjectMemoryModel.loadErrorMessage(URLError(.unknown)))
            } else {
                if let refreshError = model.refreshError {
                    errorView(refreshError)
                }
                if model.entries.isEmpty {
                    emptyView
                } else {
                    if model.showAll {
                        searchAndFilters
                    }
                    if model.hasNoResults {
                        noResultsView
                    } else {
                        ForEach(model.shownEntries) { entry in
                            memoryRow(entry)
                        }
                    }
                    if model.entries.count > KBProjectMemoryModel.shownLimit {
                        Button {
                            model.toggleExpanded()
                        } label: {
                            DisclosureLabel(kind: .all(model.entries.count), open: model.showAll)
                        }
                    }
                }
            }
        } header: {
            HStack(spacing: Theme.Space.sm) {
                Text("Project Memory")
                Text("\(model.entries.count)")
                    .foregroundStyle(Color.secondary.opacity(0.7))
                    .monospacedDigit()
            }
        } footer: {
            Text("Persona keeps outcomes, decisions and pitfalls from this project's work and gives them to new Agents and later tasks. Retire one that is no longer true; it stops being used but stays on file.")
        }
    }

    private var emptyView: some View {
        Text("No active project memory yet. Outcomes, decisions and pitfalls from this project's work will appear here.")
            .font(Theme.Font.body)
            .foregroundStyle(.secondary)
            .padding(.vertical, Theme.Space.sm)
    }

    private var searchAndFilters: some View {
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            HStack(spacing: Theme.Space.sm) {
                Image(systemName: Theme.Icon.search)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .accessibilityHidden(true)
                TextField("Search", text: $model.query)
                    .font(Theme.Font.body)
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .accessibilityLabel("Search")
                if !model.query.isEmpty {
                    Button {
                        model.cancel(.search)
                    } label: {
                        Image(systemName: Theme.Icon.clear)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .tapTargetOutset(.all)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Clear Search")
                }
            }
            FlowLayoutRow(spacing: Theme.Space.xs, lineSpacing: Theme.Space.sm) {
                ForEach(model.filterOptions) { option in
                    BUIFilterChip(
                        KBProjectMemoryModel.filterLabel(option.id),
                        count: option.count,
                        isActive: model.typeFilter == option.id
                    ) {
                        model.setTypeFilter(option.id)
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(.vertical, Theme.Space.xs)
    }

    private var noResultsView: some View {
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            Text("No results")
                .font(Theme.Font.body)
                .foregroundStyle(.secondary)
            Button {
                model.cancel(.filters)
            } label: {
                Text("Clear Filters")
                    .font(Theme.Font.label)
                    .tapTargetOutset()
            }
            .buttonStyle(.borderless)
            .tint(Theme.accent)
        }
        .padding(.vertical, Theme.Space.sm)
    }

    private func errorView(_ message: String) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            HStack(alignment: .top, spacing: Theme.Space.sm) {
                Image(systemName: Theme.Icon.error)
                    .foregroundStyle(Theme.danger)
                Text(message)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(Theme.danger)
            }
            Button {
                Task { await model.retry() }
            } label: {
                Label("Retry", systemImage: Theme.Icon.retry)
                    .font(Theme.Font.label)
                    .lineLimit(1)
                    .fixedSize()
            }
            .buttonStyle(.borderless)
            .tint(Theme.accent)
        }
        .padding(.vertical, Theme.Space.xs)
    }

    private func memoryRow(_ entry: KBProjectMemoryEntry) -> some View {
        HStack(alignment: .top, spacing: Theme.Space.sm) {
            Button {
                model.expand(entry)
            } label: {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.sm) {
                        KBPill(
                            text: KBProjectMemoryModel.kindLabel(entry.type),
                            tint: KBProjectMemoryModel.kindTint(entry.type)
                        )
                        if !entry.dateText.isEmpty {
                            Text(entry.dateText)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.tertiary)
                                .lineLimit(1)
                        }
                    }
                    Text(entry.text)
                        .font(Theme.Font.body)
                        .foregroundStyle(.primary)
                        .multilineTextAlignment(.leading)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)

            Button(role: .destructive) {
                model.confirm(entry)
            } label: {
                Label("Retire", systemImage: Theme.Icon.delete)
                    .font(Theme.Font.captionStrong)
                    .lineLimit(1)
                    .fixedSize()
                    .tapTargetOutset()
            }
            .buttonStyle(.borderless)
            .disabled(model.retireBusy)
        }
        .padding(.vertical, Theme.Space.xxs)
        .listRowBackground(model.selected?.id == entry.id ? Theme.accentTint : nil)
    }
}

struct KBProjectMemoryRetireSheet: View {
    @Bindable var model: KBProjectMemoryModel

    var body: some View {
        NavigationStack {
            Form {
                if let entry = model.retiring {
                    Section {
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            HStack(spacing: Theme.Space.sm) {
                                KBPill(
                                    text: KBProjectMemoryModel.kindLabel(entry.type),
                                    tint: KBProjectMemoryModel.kindTint(entry.type)
                                )
                                if !entry.dateText.isEmpty {
                                    Text(entry.dateText)
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.tertiary)
                                }
                            }
                            Text(entry.text)
                                .font(Theme.Font.body)
                                .textSelection(.enabled)
                        }
                    }
                }

                Section {
                    TextField(
                        "Why is this outdated? Saved with the retirement note.",
                        text: $model.reason,
                        axis: .vertical
                    )
                    .lineLimit(2...4)
                    .disabled(model.retireBusy)
                } header: {
                    Text("Reason (optional)")
                } footer: {
                    HStack(spacing: Theme.Space.sm) {
                        Text(model.reasonOverLimit
                            ? "Keep the reason within 500 characters."
                            : "One line, up to 500 characters.")
                            .foregroundStyle(model.reasonOverLimit ? Theme.danger : .secondary)
                        Spacer(minLength: 0)
                        Text("\(model.reasonCount)/\(KBProjectMemoryModel.reasonLimit)")
                            .monospacedDigit()
                            .foregroundStyle(model.reasonOverLimit ? Theme.danger : .secondary)
                    }
                }

                if let retireError = model.retireError {
                    Section {
                        Label(retireError, systemImage: Theme.Icon.error)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(Theme.danger)
                    }
                }
            }
            .navigationTitle("Retire This Memory?")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(disabled: model.retireBusy) {
                    model.cancelRetire()
                }
                ToolbarItem(placement: .confirmationAction) {
                    if model.retireBusy {
                        ProgressView()
                    } else {
                        Button(role: .destructive) {
                            Task { await model.confirm() }
                        } label: {
                            Text("Retire")
                        }
                        .disabled(!model.canConfirmRetire)
                    }
                }
            }
            .interactiveDismissDisabled(model.retireBusy)
        }
    }
}
#endif
