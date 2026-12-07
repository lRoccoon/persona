import SwiftUI
import PersonaWire

// Agents › ⋯ › Archived Agents (#19202): the hub's archived Agents (docs/protocol/protocol.md "Agent session archives"),
// newest first, each restored on its own. Archiving moves nothing and deletes nothing: restoring lists it again, and a
// message to it resumes it. Closed spaces' Agents land here once their Undo has gone.

/// The Archived Agents page.
nonisolated struct ArchivedAgentsRoute: Hashable {}

extension APIClient {
    /// `GET /api/v1/sessions/archived`.
    func archivedAgents() async throws -> [Session] {
        try await get("/api/v1/sessions/archived", as: SessionsResponse.self).sessions
    }

    /// `POST /api/v1/sessions/{mid}/{sid}/unarchive`.
    func unarchiveAgent(_ k: SessionKey) async throws {
        try await post("/api/v1/sessions/\(k.machineID)/\(k.sessionID)/unarchive")
    }
}

extension ArchivedAgentsModel.Deps {
    /// The app's hubs.
    @MainActor static var shared: Self {
        Self(hubs: { AppModel.shared.groupIDs.compactMap { g in AppModel.shared.api(g).map { (group: g, api: $0) } } },
             refresh: { await AppModel.shared.refresh() }, toast: { AppModel.shared.toast = $0 })
    }
}

@MainActor @Observable
final class ArchivedAgentsModel {
    struct Deps {
        /// Each group of hubs and its client.
        var hubs: () -> [(group: String, api: APIClient)]
        var refresh: () async -> Void
        var toast: (Toast) -> Void
    }

    private let deps: Deps
    private(set) var state: Loadable<[Session]> = .loading
    private(set) var restoring: Set<SessionKey> = []

    init(deps: Deps) { self.deps = deps }

    /// Every hub's archived Agents, newest first; a hub that fails fails the list (a partial one would look complete).
    func load() async {
        do {
            var all: [Session] = []
            for hub in deps.hubs() {
                all += try await hub.api.archivedAgents().map { var s = $0; s.group = hub.group; return s }
            }
            state = .loaded(all.sorted { ($0.updatedAt ?? .distantPast) > ($1.updatedAt ?? .distantPast) })
        } catch {
            state = .failed(error.shown ?? error.localizedDescription)
        }
    }

    func restore(_ s: Session) async {
        guard let api = deps.hubs().first(where: { $0.group == s.group })?.api, !restoring.contains(s.key) else { return }
        restoring.insert(s.key)
        defer { restoring.remove(s.key) }
        do {
            try await api.unarchiveAgent(s.key)
            if case .loaded(let list) = state { state = .loaded(list.filter { $0.key != s.key }) }
            Haptics.success()
            deps.toast(Toast(String(localized: "archivedAgents.restored", defaultValue: "Restored"), style: .success))
            await deps.refresh()
        } catch {
            Haptics.error()
            deps.toast(Toast(error.shown ?? error.localizedDescription, style: .error))
        }
    }
}

struct ArchivedAgentsView: View {
    @Environment(AppModel.self) private var model
    @State private var page: ArchivedAgentsModel

    init(deps: ArchivedAgentsModel.Deps) {
        _page = State(initialValue: ArchivedAgentsModel(deps: deps))
    }

    var body: some View {
        LoadableContent(state: page.state, retry: { Task { await page.load() } }) { list in
            List {
                ForEach(list) { s in row(s).themedRow() }
            }
            .listStyle(.plain)
            .overlay {
                if list.isEmpty {
                    EmptyStateView(symbol: Theme.Icon.archive, title: String(localized: "archivedAgents.empty", defaultValue: "No archived Agents"),
                                   message: String(localized: "archivedAgents.emptyHint",
                                                   defaultValue: "Agents you archive, or close with their space, show up here."))
                }
            }
            .refreshable { await page.load() }
        }
        .themedPage()
        .navigationTitle(String(localized: "archivedAgents.title", defaultValue: "Archived Agents"))
        .navigationBarTitleDisplayMode(.inline)
        .task { await page.load() }
    }

    private func row(_ s: Session) -> some View {
        HStack(spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(s.displayTitle).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                    .accessibilityIdentifier("archived-agent")
                Text([model.machine(s.machineRef)?.title, s.folderName.isEmpty ? nil : s.folderName, s.updatedAt.map { WhenText.text(of: $0) }]
                    .compactMap { $0 }.joined(separator: " · "))
                    .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            if page.restoring.contains(s.key) {
                ProgressView()
            } else {
                Button { Task { await page.restore(s) } } label: {
                    Text("Restore").lineLimit(1)
                }
                .themedButton()
                .accessibilityIdentifier("archivedAgents.restore")
            }
        }
        .padding(.vertical, Theme.Space.xs)
        .contextMenu {
            Button { Task { await page.restore(s) } } label: { Label("Restore", systemImage: Theme.Icon.unarchive) }
        }
    }
}
