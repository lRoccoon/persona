import SwiftUI
import PersonaWire

// Close Space… (#19202) from a space's menu: the hub closes a whole space in one guarded operation (#19146,
// `POST /api/v1/machines/{mid}/spaces/close`, docs/protocol/protocol.md "Close a space"). Its preview says what happens to
// each Agent and to the workspace; the app shows that, confirms with the preview's token, and offers the answer's undo
// token in the toast. The rules (which Agents count, what is busy, when the workspace closes) are the hub's.

// MARK: - The hub's answers

nonisolated struct SpaceCloseAgent: Decodable, Sendable, Equatable, Identifiable {
    var sessionID: String
    var title: String = ""
    var outcome: String
    var archived = false
    var reason: String?
    var detail: String?
    var id: String { sessionID }

    enum CodingKeys: String, CodingKey { case sessionID = "session_id", title, outcome, archived, reason, detail }

    init(sessionID: String, title: String = "", outcome: String, archived: Bool = false, reason: String? = nil, detail: String? = nil) {
        self.sessionID = sessionID
        self.title = title
        self.outcome = outcome
        self.archived = archived
        self.reason = reason
        self.detail = detail
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        sessionID = try c.decode(String.self, forKey: .sessionID)
        title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
        outcome = try c.decodeIfPresent(String.self, forKey: .outcome) ?? ""
        archived = try c.decodeIfPresent(Bool.self, forKey: .archived) ?? false
        reason = try c.decodeIfPresent(String.self, forKey: .reason)
        detail = try c.decodeIfPresent(String.self, forKey: .detail)
    }
}

nonisolated struct SpaceCloseWorkspace: Decodable, Sendable, Equatable {
    var workspaceID: String
    var kind: String?
    /// Preview: `close` or `keep`; confirmation: `closed` or `keep`.
    var action: String
    var worktree = false
    var branch: String?
    /// Files with uncommitted changes: they stay in the folder.
    var dirty = 0
    var reason: String?
    var detail: String?

    enum CodingKeys: String, CodingKey { case workspaceID = "workspace_id", kind, action, worktree, branch, dirty, reason, detail }

    init(workspaceID: String, kind: String? = nil, action: String, worktree: Bool = false, branch: String? = nil, dirty: Int = 0,
         reason: String? = nil) {
        self.workspaceID = workspaceID
        self.kind = kind
        self.action = action
        self.worktree = worktree
        self.branch = branch
        self.dirty = dirty
        self.reason = reason
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        workspaceID = try c.decodeIfPresent(String.self, forKey: .workspaceID) ?? ""
        kind = try c.decodeIfPresent(String.self, forKey: .kind)
        action = try c.decodeIfPresent(String.self, forKey: .action) ?? ""
        worktree = try c.decodeIfPresent(Bool.self, forKey: .worktree) ?? false
        branch = try c.decodeIfPresent(String.self, forKey: .branch)
        dirty = try c.decodeIfPresent(Int.self, forKey: .dirty) ?? 0
        reason = try c.decodeIfPresent(String.self, forKey: .reason)
        detail = try c.decodeIfPresent(String.self, forKey: .detail)
    }
}

nonisolated struct SpaceClosePreview: Decodable, Sendable, Equatable {
    var ready: Bool
    var token: String?
    var agents: [SpaceCloseAgent]
    var workspace: SpaceCloseWorkspace?

    enum CodingKeys: String, CodingKey { case ready, token, agents, workspace }

    init(ready: Bool, token: String? = nil, agents: [SpaceCloseAgent], workspace: SpaceCloseWorkspace? = nil) {
        self.ready = ready
        self.token = token
        self.agents = agents
        self.workspace = workspace
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        ready = try c.decodeIfPresent(Bool.self, forKey: .ready) ?? false
        token = try c.decodeIfPresent(String.self, forKey: .token)
        agents = try c.decodeIfPresent([SpaceCloseAgent].self, forKey: .agents) ?? []
        workspace = try c.decodeIfPresent(SpaceCloseWorkspace.self, forKey: .workspace)
    }
}

nonisolated struct SpaceCloseDone: Decodable, Sendable, Equatable {
    var agents: [SpaceCloseAgent]
    var workspace: SpaceCloseWorkspace?
    var undoToken: String?

    enum CodingKeys: String, CodingKey { case agents, workspace, undoToken = "undo_token" }

    init(agents: [SpaceCloseAgent], workspace: SpaceCloseWorkspace? = nil, undoToken: String? = nil) {
        self.agents = agents
        self.workspace = workspace
        self.undoToken = undoToken
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        agents = try c.decodeIfPresent([SpaceCloseAgent].self, forKey: .agents) ?? []
        workspace = try c.decodeIfPresent(SpaceCloseWorkspace.self, forKey: .workspace)
        undoToken = try c.decodeIfPresent(String.self, forKey: .undoToken)
    }
}

nonisolated struct SpaceCloseUndone: Decodable, Sendable, Equatable {
    var restored: [String]
    var failed: [SpaceCloseAgent]

    enum CodingKeys: String, CodingKey { case restored, failed }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        restored = try c.decodeIfPresent([String].self, forKey: .restored) ?? []
        failed = try c.decodeIfPresent([SpaceCloseAgent].self, forKey: .failed) ?? []
    }
}

/// One request on the route: a preview, a confirmation or an undo.
nonisolated struct SpaceCloseRequest: Encodable, Sendable, Equatable {
    var preview: Bool?
    var sessions: [String]?
    var workspaceID: String?
    var kind: String?
    var token: String?
    var undoToken: String?

    enum CodingKeys: String, CodingKey { case preview, sessions, kind, token, workspaceID = "workspace_id", undoToken = "undo_token" }
}

extension APIClient {
    /// `POST /api/v1/machines/{mid}/spaces/close`: decoded as `T` (the preview, the confirmation or the undo's answer).
    /// The confirmation waits for each Agent's computer and the workspace's close (the hub allows five minutes).
    func spaceClose<T: Decodable>(machine: String, _ body: SpaceCloseRequest, as: T.Type = T.self) async throws -> T {
        try await post("/api/v1/machines/\(machine)/spaces/close", body: body, timeout: 180, as: T.self)
    }
}

// MARK: - What is closed

/// The space a Close Space… names: its computer, its Agents and its terminal workspace, if it has one.
nonisolated struct CloseSpaceTarget: Identifiable, Equatable, Sendable {
    var machine: MachineRef
    var name: String
    var sessions: [String]
    var workspaceID: String?
    var kind: String?
    var id: String { machine.path + "|" + name + "|" + sessions.joined(separator: ",") }

    /// The group's Agents and every other live Agent of its workspace on that computer (a pinned one is listed apart, and
    /// the hub refuses a close that leaves one of the workspace's out). The workspace's kind is read from all of them: the
    /// group may hold only the folder's conversations on a runtime, its engine's Agents pinned apart (#24961).
    static func of(_ g: SpaceGroup, all: [Session]) -> CloseSpaceTarget {
        let workspace = g.looseFolder == nil ? NodeMenu.workspaceID(g) : nil
        var ids = g.sessions.filter { !$0.assistant }.map(\.sessionID)
        var others: [Session] = []
        if let workspace {
            for s in all where s.machineRef == g.machineRef && s.state.isLive && !s.assistant
                && (s.workspaceID == workspace || s.spaceID == workspace) && !ids.contains(s.sessionID) {
                ids.append(s.sessionID)
                others.append(s)
            }
        }
        return CloseSpaceTarget(machine: g.machineRef, name: g.name, sessions: ids, workspaceID: workspace,
                                kind: workspace == nil ? nil : NodeMenu.kind(of: g.sessions + others))
    }

    var preview: SpaceCloseRequest { SpaceCloseRequest(preview: true, sessions: sessions, workspaceID: workspaceID, kind: kind) }
}

nonisolated enum CloseSpaceWording {
    /// What happens to an Agent, as the sheet says it: the hub's reason when it gives one.
    static func outcome(_ a: SpaceCloseAgent) -> String {
        switch a.outcome {
        case "close": String(localized: "closeSpace.agent.closes", defaultValue: "Closes")
        case "archive": String(localized: "closeSpace.agent.archives", defaultValue: "Not running: moves to Archived")
        case "gone": String(localized: "closeSpace.agent.gone", defaultValue: "Already gone")
        default: a.reason ?? String(localized: "closeSpace.agent.stays", defaultValue: "Stays open")
        }
    }

    /// The workspace's line: it closes (its shells stop; folder, files and branch stay), or it stays and why.
    static func workspace(_ w: SpaceCloseWorkspace) -> String {
        w.action == "close"
            ? String(localized: "closeSpace.workspace.closes",
                     defaultValue: "Its terminal workspace closes, and the shells in it stop. The folder, its files and the branch stay.")
            : (w.reason ?? String(localized: "closeSpace.workspace.stays", defaultValue: "Its workspace stays open."))
    }

    /// Uncommitted files, said where the workspace closes: they stay in the folder.
    static func dirty(_ w: SpaceCloseWorkspace) -> String? {
        guard w.dirty > 0 else { return nil }
        return String(localized: "\(w.dirty) files have uncommitted changes. They stay in the folder.")
    }

    /// The toast after the close: closed, or what is still open and why.
    static func done(_ d: SpaceCloseDone) -> String {
        let open = d.agents.first { $0.outcome != "closed" && $0.outcome != "not_running" && $0.outcome != "gone" }
        if let reason = open?.reason ?? (d.workspace?.action == "keep" ? d.workspace?.reason : nil) {
            return String(localized: "Space closed. \(reason)")
        }
        return String(localized: "closeSpace.done", defaultValue: "Space closed")
    }
}

// MARK: - The sheet's logic

@MainActor @Observable
final class CloseSpaceModel {
    struct Deps {
        var api: (String) -> APIClient?
        var refresh: () async -> Void
        var toast: (Toast) -> Void
    }

    enum Phase: Equatable {
        case loading
        case loaded(SpaceClosePreview)
        case failed(String)
    }

    let target: CloseSpaceTarget
    private let deps: Deps
    private(set) var phase: Phase = .loading
    private(set) var closing = false

    init(target: CloseSpaceTarget, deps: Deps) {
        self.target = target
        self.deps = deps
    }

    func load() async {
        guard let api = deps.api(target.machine.group) else {
            phase = .failed(String(localized: "Not connected to the hub [App Model 93d955]"))
            return
        }
        phase = .loading
        do {
            phase = .loaded(try await api.spaceClose(machine: target.machine.id, target.preview, as: SpaceClosePreview.self))
        } catch {
            phase = .failed(Self.describe(error))
        }
    }

    /// Closes it with the preview's token; true when the hub did (the sheet goes, the toast offers Undo).
    func confirm() async -> Bool {
        guard case .loaded(let preview) = phase, let token = preview.token, let api = deps.api(target.machine.group), !closing else { return false }
        closing = true
        defer { closing = false }
        do {
            let done = try await api.spaceClose(machine: target.machine.id, SpaceCloseRequest(token: token), as: SpaceCloseDone.self)
            Haptics.success()
            deps.toast(Toast(CloseSpaceWording.done(done), style: .success, action: done.undoToken.map { undo in
                // Held by the toast: the sheet and its model are gone by the time it is tapped.
                Toast.Action(title: String(localized: "Undo")) { [self] in Task { await self.undo(undo) } }
            }, duration: .seconds(10)))
            await deps.refresh()
            return true
        } catch {
            Haptics.error()
            // Busy since, or the list changed: the preview is read again to say so.
            phase = .failed(Self.describe(error))
            return false
        }
    }

    /// Restores the Agents the close archived (the hub keeps the undo for 10 minutes).
    func undo(_ token: String) async {
        guard let api = deps.api(target.machine.group) else { return }
        do {
            let undone = try await api.spaceClose(machine: target.machine.id, SpaceCloseRequest(undoToken: token), as: SpaceCloseUndone.self)
            deps.toast(Toast(undone.failed.isEmpty
                             ? String(localized: "Restored \(undone.restored.count) Agents")
                             : String(localized: "closeSpace.undonePartly",
                                      defaultValue: "Some Agents couldn't be restored. Restore them from Archived Agents."),
                             style: undone.failed.isEmpty ? .success : .error))
            await deps.refresh()
        } catch {
            deps.toast(Toast(Self.describe(error), style: .error))
        }
    }

    /// An error as the sheet says it; a hub without the route is told to update.
    static func describe(_ error: Error) -> String {
        if let e = error as? APIError, [404, 405, 501].contains(e.status), e.code != "space_changed" {
            return String(localized: "closeSpace.tooOld", defaultValue: "This hub can't close spaces yet. Update it first.")
        }
        return error.shown ?? error.localizedDescription
    }
}

// MARK: - The sheet

/// Close Space…: the hub's preview, then the destructive button.
struct CloseSpaceSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var sheet: CloseSpaceModel

    init(target: CloseSpaceTarget, deps: CloseSpaceModel.Deps) {
        _sheet = State(initialValue: CloseSpaceModel(target: target, deps: deps))
    }

    var body: some View {
        NavigationStack {
            content
                .themedPage()
                .navigationTitle(String(localized: "Close “\(sheet.target.name)”?"))
                .navigationBarTitleDisplayMode(.inline)
                .toolbar {
                    SheetClose(disabled: sheet.closing) { dismiss() }
                    // In the bar, where it shows whatever the text size and the sheet's height (in the form it sat
                    // below the fold of the half-height sheet).
                    ToolbarItem(placement: .confirmationAction) {
                        if sheet.closing {
                            ProgressView()
                        } else if case .loaded(let preview) = sheet.phase {
                            Button(role: .destructive) {
                                Task { if await sheet.confirm() { dismiss() } }
                            } label: {
                                Text(String(localized: "closeSpace.confirm", defaultValue: "Close Space"))
                                    .foregroundStyle(preview.ready ? Theme.danger : Color.secondary)
                            }
                            .lineLimit(1)
                            .disabled(!preview.ready)
                            .accessibilityIdentifier("closeSpace.confirm")
                        }
                    }
                }
        }
        .task { await sheet.load() }
        .presentationDetents([.medium, .large])
        .interactiveDismissDisabled(sheet.closing)
    }

    @ViewBuilder private var content: some View {
        switch sheet.phase {
        case .loading:
            ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
        case .failed(let message):
            EmptyStateView(symbol: Theme.Icon.error, title: String(localized: "closeSpace.failed", defaultValue: "Couldn't close the space"),
                           message: message, action: (title: String(localized: "Retry"), run: { Task { await sheet.load() } }))
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .padding(Theme.Space.page)
        case .loaded(let preview):
            form(preview)
        }
    }

    private func form(_ preview: SpaceClosePreview) -> some View {
        Form {
            Section {
                ForEach(preview.agents) { a in
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(a.title.isEmpty ? String(localized: "An agent") : a.title).font(Theme.Font.body).lineLimit(2)
                        Text(CloseSpaceWording.outcome(a))
                            .font(Theme.Font.label)
                            .foregroundStyle(a.outcome == "blocked" ? Theme.cautionText : Color.secondary)
                    }
                    .accessibilityElement(children: .combine)
                    .accessibilityIdentifier("closeSpace.agent")
                }
            } header: {
                Text("Agents")
            }
            if let w = preview.workspace {
                Section {
                    Text(CloseSpaceWording.workspace(w)).font(Theme.Font.secondary)
                    if w.action == "close", let dirty = CloseSpaceWording.dirty(w) {
                        Text(dirty).font(Theme.Font.secondary).foregroundStyle(Theme.cautionText)
                            .accessibilityIdentifier("closeSpace.dirty")
                    }
                } header: {
                    Text(String(localized: "closeSpace.workspace", defaultValue: "Workspace"))
                }
            }
            Section {
            } footer: {
                Text(preview.ready
                     ? String(localized: "closeSpace.footer",
                              defaultValue: "Closed Agents move to Archived Agents. You can undo for 10 minutes; after that, restore them there one by one.")
                     : String(localized: "closeSpace.blocked", defaultValue: "An Agent here is busy. Wait for it to finish or stop it, then close the space."))
            }
        }
    }
}
