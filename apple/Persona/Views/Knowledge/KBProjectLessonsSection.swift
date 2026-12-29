#if os(iOS)
import SwiftUI
import PersonaWire

/// Reads a project's lessons through the same visibility gate and single-flight coalescing as project memory:
/// at most one read in flight plus one trailing re-read, and a hidden page only remembers refreshes until it returns.
@MainActor
@Observable
final class KBProjectLessonsModel {
    private(set) var list: KBProjectLessonsList?

    private var gate: KBProjectRefreshGate = .initial
    private var hasLoadedScope = false
    private var projectID = ""
    private var api: APIClient?
    private var loadToken = 0
    private var activeLoadToken: Int?
    private var loadGeneration = 0
    private var trailingLoad = false

    func activate(projectID: String, api: APIClient?) async {
        let sameScope = isSameScope(projectID: projectID, api: api)
        if sameScope {
            self.projectID = projectID
            self.api = api
            if hasLoadedScope || activeLoadToken != nil { return }
        }
        await load(projectID: projectID, api: api)
    }

    func requestRefresh(projectID: String, api: APIClient?) async {
        let sameScope = isSameScope(projectID: projectID, api: api)
        if sameScope {
            self.projectID = projectID
            self.api = api
        } else {
            resetScope(projectID: projectID, api: api)
        }
        guard api != nil else { return }
        guard gate.request() else { return }
        await load(projectID: projectID, api: api)
    }

    func updateVisibility(mounted: Bool? = nil, tabActive: Bool? = nil, sceneActive: Bool? = nil) async {
        let wasVisible = gate.isVisible
        let wasEverVisible = gate.everVisible
        let catchUp = gate.update(mounted: mounted, tabActive: tabActive, sceneActive: sceneActive)
        let becameVisible = gate.isVisible && !wasVisible
        guard becameVisible, let api, !projectID.isEmpty else { return }
        guard catchUp || wasEverVisible else { return }
        await load(projectID: projectID, api: api)
    }

    /// Explicit read (409 conflict refresh or retry): unconditional and single-flight.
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
        if activeLoadToken != nil && sameScope {
            trailingLoad = true
            return
        }
        await performLoad(projectID: projectID, api: api)
    }

    func apply(_ updated: KBProjectLessonsList) {
        list = updated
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
            do {
                let loaded = try await api.kbProjectLessons(projectID)
                if Task.isCancelled { return }
                guard generation == loadGeneration else { return }
                hasLoadedScope = true
                list = loaded
            } catch {
                if Task.isCancelled || Self.isCancellation(error) { return }
                guard generation == loadGeneration else { return }
                hasLoadedScope = true
                if let err = error as? APIError, err.status == 404 || err.status == 405 || err.status == 501 {
                    // Older hub without project lessons endpoint - stay silent.
                    list = nil
                }
                // Non-blocking secondary section: keep the last list on a transient failure.
            }
            guard trailingLoad else { return }
        }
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
        activeLoadToken = nil
        trailingLoad = false
        hasLoadedScope = false
        gate.clearPending()
        list = nil
    }

    nonisolated static func isCancellation(_ error: Error) -> Bool {
        if error is CancellationError { return true }
        if let url = error as? URLError, url.code == .cancelled { return true }
        return false
    }
}

/// Web-aligned Project Lessons section on a Knowledge Base project page (`GET/PUT/DELETE /api/v1/kb/projects/{id}/lessons`).
/// Silently stays hidden when a project has no lessons or when talking to an older hub that returns 404/405/501.
struct KBProjectLessonsSection: View {
    @Environment(AppModel.self) private var model
    @Environment(\.knowledgeSettingsAPI) private var api
    var projectID: String
    var refreshToken: Int = 0
    var pageMounted: Bool = true
    var tabActive: Bool = true
    var sceneActive: Bool = true

    @State private var lessons = KBProjectLessonsModel()
    @State private var showAll = false
    @State private var editing: KBProjectLesson?
    @State private var draft = ""
    @State private var saving = false
    @State private var deleting: KBProjectLesson?

    /// Mirrors Web `ProjectLessons.tsx` (`LESSONS_SHOWN = 5`, `LESSON_TEXT_MAX = 200`).
    static let initialLimit = 5
    static let maxLength = 200

    private var resolvedAPI: APIClient? {
        api ?? model.api?.currentAssistantSettings()
    }

    private var visibility: KBProjectVisibilitySnapshot {
        KBProjectVisibilitySnapshot(mounted: pageMounted, tabActive: tabActive, sceneActive: sceneActive)
    }

    var body: some View {
        Group {
            if let items = lessons.list?.lessons, !items.isEmpty {
                let visible = showAll ? items : Array(items.prefix(Self.initialLimit))
                Section {
                    ForEach(visible) { lesson in
                        lessonRow(lesson)
                            .swipeActions(edge: .trailing) {
                                Button(role: .destructive) {
                                    deleting = lesson
                                } label: {
                                    Label("Delete", systemImage: Theme.Icon.delete)
                                }
                                Button {
                                    draft = lesson.text
                                    editing = lesson
                                } label: {
                                    Label("Edit", systemImage: Theme.Icon.edit)
                                }
                                .tint(Theme.accent)
                            }
                            .contextMenu {
                                Button {
                                    draft = lesson.text
                                    editing = lesson
                                } label: {
                                    Label("Edit", systemImage: Theme.Icon.edit)
                                }
                                Button(role: .destructive) {
                                    deleting = lesson
                                } label: {
                                    Label("Delete", systemImage: Theme.Icon.delete)
                                }
                            }
                    }
                    if items.count > Self.initialLimit {
                        Button {
                            withAnimation(Theme.Motion.standard) { showAll.toggle() }
                        } label: {
                            DisclosureLabel(kind: .all(items.count), open: showAll)
                        }
                    }
                } header: {
                    HStack(spacing: Theme.Space.sm) {
                        Text("Project Lessons")
                        Text("\(items.count)")
                            .foregroundStyle(Color.secondary.opacity(0.7))
                            .monospacedDigit()
                    }
                } footer: {
                    Text("Lessons learned from accepted tasks are handed to new Agents on this project. Swipe a lesson to edit or delete it.")
                }
            }
        }
        .task(id: projectID) {
            await lessons.activate(projectID: projectID, api: resolvedAPI)
        }
        .onChange(of: refreshToken) { _, _ in
            Task { await lessons.requestRefresh(projectID: projectID, api: resolvedAPI) }
        }
        .onChange(of: visibility, initial: true) { _, now in
            Task {
                await lessons.updateVisibility(
                    mounted: now.mounted,
                    tabActive: now.tabActive,
                    sceneActive: now.sceneActive
                )
            }
        }
        .sheet(item: $editing) { lesson in
            editSheet(lesson)
        }
        .accessibleConfirmationDialog(
            String(localized: "Delete This Lesson?"),
            isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }),
            titleVisibility: .visible,
            hasCancel: true
        ) {
            if let lesson = deleting {
                Button(String(localized: "Delete"), role: .destructive) {
                    Task { await delete(lesson) }
                }
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Persona will stop passing this lesson to future Agents on this project.")
        }
    }

    private func lessonRow(_ lesson: KBProjectLesson) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(lesson.text)
                .font(Theme.Font.body)
                .foregroundStyle(lesson.stale ? .secondary : .primary)
                .fixedSize(horizontal: false, vertical: true)
            HStack(spacing: Theme.Space.sm) {
                KBPill(text: Self.kindLabel(lesson.kind), tint: lesson.stale ? nil : Theme.accent)
                if lesson.seen > 1 {
                    KBPill(text: String(localized: "Seen \(lesson.seen)×"))
                }
                if lesson.edited {
                    KBPill(text: String(localized: "Edited"))
                }
                if lesson.stale {
                    KBPill(text: String(localized: "Stale"))
                }
                Spacer(minLength: 0)
            }
            if let first = lesson.sources?.first, let title = first.title, !title.isEmpty {
                let extra = max(0, (lesson.sources?.count ?? 1) - 1)
                Text(extra > 0 ? String(localized: "From: \(title) +\(extra)") : String(localized: "From: \(title)"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.tertiary)
                    .lineLimit(1)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
    }

    private func editSheet(_ lesson: KBProjectLesson) -> some View {
        let trimmed = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        let overLimit = trimmed.count > Self.maxLength
        return NavigationStack {
            Form {
                Section {
                    TextField("Lesson text", text: $draft, axis: .vertical)
                        .lineLimit(3...8)
                } footer: {
                    HStack {
                        Text(overLimit ? String(localized: "Keep lessons within \(Self.maxLength) characters.") : String(localized: "Handed to new Agents started on this project."))
                            .foregroundStyle(overLimit ? Theme.danger : Color.secondary)
                        Spacer()
                        Text("\(trimmed.count)/\(Self.maxLength)")
                            .monospacedDigit()
                            .foregroundStyle(overLimit ? Theme.danger : Color.secondary)
                    }
                }
            }
            .navigationTitle("Edit Lesson")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { editing = nil }
                ToolbarItem(placement: .confirmationAction) {
                    Button("Save") {
                        Task { await save(lesson, text: trimmed) }
                    }
                    .disabled(saving || trimmed.isEmpty || overLimit)
                }
            }
        }
    }

    private func load() async {
        guard let client = resolvedAPI else { return }
        await lessons.load(projectID: projectID, api: client)
    }

    private func save(_ lesson: KBProjectLesson, text: String) async {
        guard let client = api ?? model.api?.currentAssistantSettings(), !saving else { return }
        saving = true
        defer { saving = false }
        do {
            lessons.apply(try await client.kbUpdateProjectLesson(projectID: projectID, lessonID: lesson.id, text: text))
            editing = nil
            Haptics.success()
            model.toast = Toast(String(localized: "Lesson updated"), style: .success)
        } catch let err as APIError where err.status == 409 {
            await load()
            editing = nil
            model.toast = Toast(String(localized: "Lesson changed on another device — refreshed."), style: .info)
        } catch {
            Haptics.error()
            model.toast = Toast(error.shown ?? error.localizedDescription, style: .error)
        }
    }

    private func delete(_ lesson: KBProjectLesson) async {
        guard let client = api ?? model.api?.currentAssistantSettings() else { return }
        deleting = nil
        do {
            lessons.apply(try await client.kbDeleteProjectLesson(projectID: projectID, lessonID: lesson.id))
            Haptics.success()
            model.toast = Toast(String(localized: "Lesson deleted"), style: .success)
        } catch let err as APIError where err.status == 409 {
            await load()
            model.toast = Toast(String(localized: "Lesson changed on another device — refreshed."), style: .info)
        } catch {
            Haptics.error()
            model.toast = Toast(error.shown ?? error.localizedDescription, style: .error)
        }
    }

    nonisolated static func kindLabel(_ kind: String) -> String {
        switch kind {
        case "repeated_mistake": String(localized: "Repeated mistake")
        case "missing_context": String(localized: "Missing context")
        case "wasted_step": String(localized: "Wasted step")
        case "improvement": String(localized: "Improvement")
        default: kind.replacingOccurrences(of: "_", with: " ").capitalized
        }
    }
}
#endif
