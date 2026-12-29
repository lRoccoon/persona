import BeautifulUI
import MarkdownUI
import PersonaKit
import SwiftUI
import PersonaWire

/// What Persona knows (the hub's ~/.persona/data, docs/assistant/knowledge.md): projects first, then chats, people, docs, meetings and
/// events, most important and most relevant first. Not a browser of Feishu: every row is Persona' own digest, and the
/// way out is handing it to Persona or an Agent.
///
/// Layout (2026-10-31 redo): a row of kind chips instead of a six-way segmented control, a tag menu instead of a second
/// chip row, projects grouped into Focus / Active / Done / Not a Project, and search hits that open their entry.
struct KnowledgeView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shell) private var shell
    #if os(iOS)
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    #endif
    @State private var kind: KBKind = .projects
    @State private var tag: String?
    @State private var lists: [KBKind: KBList] = [:]
    @State private var listContext: APIClient?
    @State private var error: String?
    @State private var query = ""
    @State private var results: [KBResult]?
    /// What `results` were found for (the field may already say more).
    @State private var resultsFor = ""
    @State private var searchError: String?
    @State private var showIgnored = false
    @State private var showMap = false
    /// Organize knowledge points by topic, read when the topics list comes back empty (off says why).
    @State private var curating: Bool?
    /// The project the user asked to delete, while the question is up.
    @State private var deletingProject: KBEntry?
    /// The recording a swipe asked to delete (its row shows the question), and why a delete failed (#8731).
    @State private var deletingRecording: UUID?
    /// A recording row's recording while Rename is open (#8873).
    @State private var renamingRecording: UUID?
    @State private var recordingFailure: String?
    /// Active selection for `DuoMasterDetail` two-column Knowledge layout on Duo/wide screens.
    @State private var selectedEntry: KBSplitSelection?
    /// Projects taken off the list while their deletion is sent.
    @State private var hiddenProjects: Set<String> = []
    #if DEBUG
    @State private var debugEntry: KBEntry?
    @State private var debugAsked = false
    @State private var debugRecording: UUID?
    #endif

    private var list: KBList? { lists[kind] }
    /// Searching only once there is text besides spaces: `search()` trims the same way and asks for nothing when that
    /// leaves nothing, so the results area would spin for good on a field of spaces (#4086).
    private var searching: Bool { !query.trimmingCharacters(in: .whitespaces).isEmpty }

    /// `kind`: the list it opens on (the Meetings page's All Meetings opens meetings, #8731); recordings' is meetings'.
    init(kind: KBKind = .projects) {
        _kind = State(initialValue: kind.listedAs)
    }

    private var kindBar: some View {
        KBKindBar(kind: $kind)
            .listRowBackground(Color.clear)
            .listRowInsets(EdgeInsets(top: 2, leading: 0, bottom: 2, trailing: 0))
            .unclippedListRow() // the first pills reach the cell's rounded corners (#7735)
    }

    private var defaultSplitSelection: KBSplitSelection? {
        if searching {
            return results?.first.map { KBSplitSelection(entry: $0.entry, query: resultsFor) }
        }
        guard let items = list?.items else { return nil }
        let visible = items.filter { (!hiddenProjects.contains($0.id) || $0.kind != KBKind.projects.rawValue) && !deletedHere($0) }
        if kind == .projects {
            let active = visible.filter { !$0.projectDone && !$0.projectIgnored }
            let focus = active.filter { $0.importance == "P0" || $0.importance == "P1" }
            if let first = focus.first ?? active.first ?? visible.first {
                return KBSplitSelection(entry: first, query: nil)
            }
            return nil
        }
        if kind == .topics {
            return KBTopics.ordered(visible).first.map { KBSplitSelection(entry: $0, query: nil) }
        }
        if kind == .meetings {
            return KBList.newestFirst(visible).first.map { KBSplitSelection(entry: $0, query: nil) }
        }
        return visible.first.map { KBSplitSelection(entry: $0, query: nil) }
    }

    var body: some View {
        #if os(iOS)
        if horizontalSizeClass == .regular {
            DuoMasterDetail(selection: $selectedEntry,
                            minSplitWidth: Theme.Size.knowledgeMapTwoColumns,
                            firstSelection: defaultSplitSelection,
                            onDismissDetail: {
                                selectedEntry = nil
                                Task { await load() }
                            }) {
                masterList
                    .environment(\.kbSplitSelect) { selectedEntry = $0 }
                    .environment(\.kbSplitSelectedKey, selectedEntry.map { "\($0.entry.kind)/\($0.entry.id)" })
            } detail: { chosen in
                KnowledgeDetailView(entry: chosen.entry, query: chosen.query)
                    .id("\(chosen.entry.kind)/\(chosen.entry.id)|\(chosen.query ?? "")")
                    .environment(\.knowledgeSettingsAPI, listContext)
            } placeholder: {
                SplitPlaceholder(symbol: Theme.Icon.knowledge,
                                 title: String(localized: "Pick an Entry"),
                                 message: String(localized: "Tap a project, person, chat, or document on the left to inspect it here."))
            }
        } else {
            masterList
        }
        #else
        masterList
        #endif
    }

    private var masterList: some View {
        #if os(iOS)
        DuoSplitChromeReader { chromeActive in
            masterListBody(chromeActive: chromeActive)
        }
        #else
        masterListBody(chromeActive: false)
        #endif
    }

    private func masterListBody(chromeActive: Bool) -> some View {
        let baseList = List {
            // Search covers every kind: the chips (one of them lit) would say otherwise.
            if !searching {
                Section { kindBar }
                    .listSectionSpacing(.compact)
            }
            if searching {
                searchResults
            } else if let list {
                content(list)
            } else if let error {
                Section { Label(error, systemImage: Theme.Icon.error).foregroundStyle(Theme.danger).font(Theme.Font.caption) }
            } else {
                Section { ProgressView().frame(maxWidth: .infinity).padding(.vertical, Theme.Space.xl) }.listRowBackground(Color.clear)
            }
        }
        .listStyle(.insetGrouped)
        .devScreen("knowledge")
        .alert("Couldn't Finish", isPresented: Binding(get: { recordingFailure != nil }, set: { if !$0 { recordingFailure = nil } })) {
            Button("OK [Recordings Section de32e2]") { recordingFailure = nil }.lineLimit(1)
        } message: { Text(recordingFailure ?? "") }
        .recordingRename($renamingRecording)
        .themedPage()

        return Group {
            #if os(iOS)
            if chromeActive {
                DuoSearchableMasterColumn(
                    title: String(localized: "Knowledge"),
                    surfaceColor: Theme.groupedPage,
                    searchPrompt: String(localized: "Search profiles and chat history"),
                    query: $query
                ) { search in
                    DuoGlassCircleButton(
                        symbol: Theme.Icon.search,
                        label: String(localized: "Search"),
                        id: "kb.split.search",
                        tint: search.tint
                    ) {
                        search.toggle()
                    }
                    Menu {
                        tagChoices
                    } label: {
                        DuoGlassCircleLabel(
                            symbol: tag == nil ? Theme.Icon.filter : Theme.Icon.filterActive,
                            tint: tag == nil ? nil : Theme.accent
                        )
                    }
                    .accessibilityLabel(tag.map { String(localized: "Filter by tag, currently #\($0)") } ?? String(localized: "Filter by tag"))
                    DuoGlassCircleButton(
                        symbol: Theme.Icon.knowledgeMap,
                        label: String(localized: "Knowledge Map"),
                        id: "kb.map"
                    ) {
                        showMap = true
                    }
                } content: {
                    baseList
                }
            } else {
                baseList
                    .pageSearchable(text: $query, placement: .navigationBarDrawer(displayMode: .always), prompt: String(localized: "Search profiles and chat history"))
            }
            #else
            baseList
                .pageSearchable(text: $query, placement: .navigationBarDrawer(displayMode: .always), prompt: String(localized: "Search profiles and chat history"))
            #endif
        }
        .detailTitle(String(localized: "Knowledge"))
        .navigationBarTitleDisplayMode(.inline)
        .pageToolbar {
            #if os(iOS)
            if shell != nil {
                ToolbarItem(placement: .topBarTrailing) {
                    Menu {
                        tagChoices
                        Button { showMap = true } label: { Label("Knowledge Map", systemImage: Theme.Icon.knowledgeMap) }
                            .accessibilityIdentifier("kb.map")
                    } label: { ToolbarIcon(Theme.Icon.more) }
                    .tint(.primary)
                        .accessibilityLabel("More")
                }
            } else {
                legacyToolbar
            }
            #else
            legacyToolbar
            #endif
        }
        .navigationDestination(isPresented: $showMap) { KnowledgeMapView() }
        // Always shown: the drawer that hides on scroll folded away as soon as results replaced the list (the chips
        // row goes), taking the typed text out of sight (2026-10-31).
        .task(id: "\(query)|\(model.assistantManagerID ?? "")|\(model.config?.url.absoluteString ?? "")") { await search() }
        .task(id: "\(kind.rawValue)|\(tag ?? "")|\(model.assistantManagerID ?? "")|\(model.config?.url.absoluteString ?? "")") { await load() }
        .environment(\.knowledgeSettingsAPI, listContext)
        .onChange(of: kind) { showIgnored = false }
        .refreshable { await load() }
        // Entries open with view-based links, not `navigationDestination(for:)`: this page is itself pushed with
        // `navigationDestination(isPresented:)`, and a value-pushed page on top of that lands *under* it (docs/lessons/ios.md):
        // a hit seemed not to open, and back showed the entry's ⚠️ placeholder (2026-10-31).
        #if DEBUG
        // `-showKnowledgeEntry <kind>/<id>` (with `-openAssistantPage knowledge`): that entry's page, for screenshots;
        // `-showKnowledgeSearch <text>`: searching for it; `-showKnowledgeKind <kind>`: that kind's list.
        // With both, the entry opens as from that search (its matches first).
        .navigationDestination(item: $debugEntry) { e in
            KnowledgeDetailView(entry: e, query: UserDefaults.standard.string(forKey: "showKnowledgeSearch"))
        }
        // `-showRecordingSample YES`: a made-up recording (no microphone); with `-openRecording YES` its page.
        .navigationDestination(item: $debugRecording) { RecordingDetailView(id: $0) }
        .onAppear {
            if let id = RecordingSamples.installIfAsked(), UserDefaults.standard.bool(forKey: "openRecording") { debugRecording = id }
            if let q = UserDefaults.standard.string(forKey: "showKnowledgeSearch") { query = q }
            // `-showKnowledgeMap YES`: the knowledge map pushed (screenshots).
            // A moment later: pushed while this page is still being pushed, the map was dropped now and then.
            if UserDefaults.standard.bool(forKey: "showKnowledgeMap") {
                Task { try? await Task.sleep(for: .seconds(1)); showMap = true }
            }
            if let k = UserDefaults.standard.string(forKey: "showKnowledgeKind").flatMap(KBKind.init(rawValue:)) { kind = k.listedAs }
            if let ref = UserDefaults.standard.string(forKey: "showKnowledgeEntry"), let slash = ref.firstIndex(of: "/") {
                let id = String(ref[ref.index(after: slash)...])
                let e = KBEntry(kind: String(ref[..<slash]), id: id, name: id, relevance: 0)
                debugEntry = e
            }
            #if os(iOS)
            if let artifactMode = UserDefaults.standard.string(forKey: "showArtifactSample"), artifactMode.hasPrefix("readonly") {
                let id = RecordingSamples.artifactReadOnlyMeeting.uuidString.lowercased()
                debugEntry = KBEntry(kind: KBKind.recordings.rawValue, id: id, name: "Q3 Launch Readiness Review", relevance: 0)
            }
            #endif
        }
        #endif
    }

    // MARK: Lists

    @ViewBuilder private func content(_ list: KBList) -> some View {
        if kind == .topics {
            topics(list)
        } else if list.items.isEmpty {
            Section {
                EmptyStateView(symbol: kind.symbol, title: tag == nil ? String(localized: "No \(kind.title) yet") : String(localized: "No \(kind.title) tagged #\(tag!)"),
                               message: kind == .meetings
                                   ? String(localized: "Meetings and notes you record on your phone, and meetings from connected apps such as Lark, show up here.")
                                   : String(localized: "The hub archives and condenses your Lark and email conversations, organizes them into projects, people, docs and meetings, and ranks them by importance and relevance."))
            }
            .listRowBackground(Color.clear)
        } else if kind == .projects {
            let active = list.items.filter { !$0.projectDone && !$0.projectIgnored }
            let focus = active.filter { $0.importance == "P0" || $0.importance == "P1" }
            let rest = active.filter { $0.importance != "P0" && $0.importance != "P1" }
            let done = list.items.filter(\.projectDone)
            let ignored = list.items.filter(\.projectIgnored)
            if !focus.isEmpty { Section { rows(focus) } header: { header(String(localized: "Focus"), focus.count) } }
            if !rest.isEmpty { Section { rows(rest) } header: { header(focus.isEmpty ? String(localized: "Active") : String(localized: "Other Active"), rest.count) } }
            if !done.isEmpty { Section { rows(done) } header: { header(String(localized: "Done [Task Sheets f28461]"), done.count) } }
            if !ignored.isEmpty {
                Section {
                    Button { withAnimation(Theme.Motion.standard) { showIgnored.toggle() } } label: {
                        HStack {
                            Text("Not a Project").foregroundStyle(.secondary)
                            Text("\(ignored.count)").foregroundStyle(.tertiary).monospacedDigit()
                            Spacer()
                            DisclosureChevron(open: showIgnored).font(Theme.Font.captionStrong).foregroundStyle(Theme.accent)
                        }
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    if showIgnored { rows(ignored) }
                } footer: {
                    Text("These only appeared in notifications, marketing emails or bot chats and won't be updated. Set them back to Active under Tag to restore them.")
                }
            }
        } else {
            // Most people are only someone in a group (no importance yet): folded under the ranked ones, as Not a Project.
            // A meeting is looked for by when it was (#8731): both newest first, the sorted ones under All, with the owner's
            // own recordings, never folded (one just ended has no importance until its summary is written).
            let byTime = kind == .meetings
            let open: (KBEntry) -> Bool = { !($0.importance ?? "").isEmpty || (byTime && $0.kind == KBKind.recordings.rawValue) }
            let ranked = tag != nil ? list.items : list.items.filter(open)
            let rest = tag != nil ? [] : list.items.filter { !open($0) }
            if !ranked.isEmpty {
                Section { rows(byTime ? KBList.newestFirst(ranked) : ranked) } header: {
                    header(tag.map { "#" + $0 } ?? (byTime ? String(localized: "All") : String(localized: "By Importance and Relevance")), ranked.count)
                }
            }
            if !rest.isEmpty {
                Section {
                    Button { withAnimation(Theme.Motion.standard) { showIgnored.toggle() } } label: {
                        HStack {
                            Text(ranked.isEmpty ? String(localized: "All") : String(localized: "Not Yet Organized")).foregroundStyle(.secondary).lineLimit(1)
                            Text("\(rest.count)").foregroundStyle(.tertiary).monospacedDigit()
                            Spacer()
                            DisclosureChevron(open: showIgnored || ranked.isEmpty).font(Theme.Font.captionStrong).foregroundStyle(Theme.accent)
                        }
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("kb.rest")
                    if showIgnored || ranked.isEmpty { rows(byTime ? KBList.newestFirst(rest) : rest) }
                } footer: {
                    if !ranked.isEmpty {
                        Text("\(kind.title) that have only appeared in groups and aren't tagged yet. Anyone who has talked with you or shows up in important chats gets organized by AI.")
                    }
                }
            }
        }
    }

    /// Topics (#7251): the map first, then every topic by importance and size; empty, it says whether curation is off.
    @ViewBuilder private func topics(_ list: KBList) -> some View {
        if list.items.isEmpty {
            Section {
                if curating == false {
                    EmptyStateView(symbol: KBKind.topics.symbol, title: String(localized: "Knowledge Points Are Off"),
                                   message: String(localized: "Turn on “Organize knowledge points by topic” in Settings › Knowledge Selection, and Persona starts curating in the background."))
                } else {
                    EmptyStateView(symbol: KBKind.topics.symbol, title: String(localized: "No Topics Yet"),
                                   message: String(localized: "In the background, Persona pulls durable knowledge out of your project timelines and chats and files it by topic. The map fills in as it does."))
                }
            }
            .listRowBackground(Color.clear)
            .task {
                guard curating == nil, let api = scopedAPI() else { return }
                curating = try? await api.assistant().kbTopics ?? true
            }
        } else {
            let points = list.items.reduce(0) { $0 + ($1.topicPoints ?? 0) }
            Section {
                Button { showMap = true } label: {
                    HStack(spacing: Theme.Space.m) {
                        IconTile(Theme.Icon.knowledgeMap, tint: Theme.accent)
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text("Knowledge Map").font(Theme.Font.heading).lineLimit(1)
                            Text("\(list.items.count) topics and \(points) knowledge points as one map")
                                .font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(2)
                        }
                        Spacer(minLength: Theme.Space.s)
                        ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.captionStrong).foregroundStyle(.tertiary)
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("kb.map.row")
            }
            Section { rows(KBTopics.ordered(list.items)) } header: { header(tag.map { "#" + $0 } ?? String(localized: "All"), list.items.count) }
        }
    }

    private func rows(_ items: [KBEntry]) -> some View {
        ForEach(items.filter { (!hiddenProjects.contains($0.id) || $0.kind != KBKind.projects.rawValue) && !deletedHere($0) }) { e in
            if e.kind == KBKind.projects.rawValue {
                projectRow(e)
            } else {
                if let id = e.localRecording, RecordingLibrary.shared.entry(id) != nil {
                    recordingRow(e, id: id)
                } else {
                    KBEntryLink(entry: e) { KBRow(entry: e) }
                }
            }
        }
    }

    /// A recording deleted on this phone (here or on its page) leaves the list at once; the hub's copy goes once the
    /// deletion syncs. The rows read the library's entries, so a deletion redraws them.
    private func deletedHere(_ e: KBEntry) -> Bool {
        guard let id = e.localRecording else { return false }
        return RecordingLibrary.shared.isDeleted(id)
    }

    /// A recording this phone made, in the meetings list (#8731): its own page opens (minutes, transcript, the meeting's
    /// conversation), and a swipe deletes it as the Meetings page's rows do (#4938), asked first.
    private func recordingRow(_ e: KBEntry, id: UUID) -> some View {
        NavigationLink {
            if RecordingLibrary.shared.entry(id)?.isDay == true { RecordingDayView(id: id) } else { RecordingOpen(id: id) }
        } label: { KBRow(entry: e) }
            .accessibilityIdentifier("kb.recording")
            // Rename (#8873): a touch and hold, and VoiceOver's actions; not a day, named by its date. Not with the hub's
            // recording module off (#15214); Delete below stays.
            .contextMenu {
                if RecordingLibrary.shared.entry(id)?.isDay == false, RecordingModule.allowance.offersWrites {
                    Button { renamingRecording = id } label: { Label("Rename", systemImage: Theme.Icon.edit) }
                }
            }
            .accessibilityAction(named: Text("Rename")) {
                if RecordingLibrary.shared.entry(id)?.isDay == false, RecordingModule.allowance.offersWrites { renamingRecording = id }
            }
            .accessibleConfirmationDialog("Delete This Recording?", isPresented: Binding(get: { deletingRecording == id }, set: { if !$0, deletingRecording == id { deletingRecording = nil } }),
                                titleVisibility: .visible) {
                Button("Delete", role: .destructive) {
                    if let message = RecordingDeletion.run(id) { recordingFailure = message }
                }
            } message: { Text("The audio on this device will be deleted now. Its text in Knowledge is removed after sync succeeds; if Knowledge is off or read-only, that deletion stays pending.") }
            .swipeActions(edge: .trailing) {
                // As on the Meetings page: none while the watch still records it, and a day is deleted on its page (it
                // stops the watch and deletes every part on the hub).
                if let local = RecordingLibrary.shared.entry(id), !local.active, !local.isDay {
                    Button { deletingRecording = id } label: { Label("Delete", systemImage: Theme.Icon.delete) }
                        .tint(Theme.danger)
                        .accessibilityIdentifier("kb.recording.delete")
                }
            }
    }

    /// A project row: Delete in its swipe actions and context menu, asked first as on the web (#4412), then undoable.
    private func projectRow(_ e: KBEntry) -> some View {
        KBEntryLink(entry: e) { KBRow(entry: e) }
            .swipeActions(edge: .trailing) {
                Button { deletingProject = e } label: { Label("Delete", systemImage: Theme.Icon.delete) }.tint(Theme.danger)
            }
            .contextMenu {
                Button(role: .destructive) { deletingProject = e } label: { Label("Delete", systemImage: Theme.Icon.delete) }
            }
            .accessibleConfirmationDialog(String(localized: "Delete This Project?"),
                                isPresented: Binding(get: { deletingProject?.id == e.id },
                                                     set: { if !$0, deletingProject?.id == e.id { deletingProject = nil } }),
                                titleVisibility: .visible, hasCancel: true) {
                Button(String(localized: "Delete"), role: .destructive) { Task { await deleteProject(e) } }
                Button("Cancel", role: .cancel) {}
            } message: {
                Text("“\(e.name)” leaves the lists, search and the assistant's context. Its chats, people and documents stay; they just stop naming it. You can undo this right after.")
            }
    }

    /// Deletes a project at once (it goes to the hub's trash); Undo brings it back from there. The undo asks the assistant
    /// the project was deleted from, even if another one is current by then.
    private func deleteProject(_ e: KBEntry) async {
        guard let api = scopedAPI() else { return }
        hiddenProjects.insert(e.id)
        let trash: KBTrashEntry
        do {
            trash = try await api.kbDeleteProject(e.id)
        } catch {
            hiddenProjects.remove(e.id)
            Haptics.error()
            model.toast = Toast(String(localized: "Couldn't delete: \(error.shown ?? error.localizedDescription)"), style: .error)
            return
        }
        lists[.projects]?.items.removeAll { $0.id == e.id }
        hiddenProjects.remove(e.id)
        Haptics.success()
        model.toast = Toast(String(localized: "Deleted “\(e.name)”"), style: .success,
                            action: Toast.Action(title: String(localized: "Undo")) { Task { await restoreProject(trash, name: e.name, api: api) } })
        await load()
    }

    private func restoreProject(_ trash: KBTrashEntry, name: String, api: APIClient) async {
        do {
            try await api.kbRestore(trash.id)
            Haptics.success()
            model.toast = Toast(String(localized: "Restored “\(name)”"), style: .success)
        } catch let e as APIError where e.status == 409 {
            Haptics.error()
            model.toast = Toast(String(localized: "Couldn't restore “\(name)”: a newer project has the same name."), style: .error)
        } catch {
            Haptics.error()
            model.toast = Toast(String(localized: "Couldn't restore: \(error.shown ?? error.localizedDescription)"), style: .error)
        }
        await load()
    }

    private func header(_ title: String, _ count: Int) -> some View {
        HStack(spacing: Theme.Space.sm) {
            Text(title)
            Text("\(count)").foregroundStyle(Color.secondary.opacity(0.7)).monospacedDigit()
        }
    }

    // MARK: Tags

    @ToolbarContentBuilder private var legacyToolbar: some ToolbarContent {
        ToolbarItem(placement: .topBarTrailing) { tagMenu }
        ToolbarItem(placement: .topBarTrailing) {
            Button { showMap = true } label: { ToolbarIcon(Theme.Icon.knowledgeMap) }
                .tint(.primary)
                .accessibilityLabel("Knowledge Map")
                .accessibilityIdentifier("kb.map")
        }
    }

    @ViewBuilder private var tagChoices: some View {
        Button { tag = nil } label: {
            if tag == nil { Label("All", systemImage: Theme.Icon.done) } else { Text("All") }
        }
        Section("Frequent Tags") {
            ForEach(list?.tags ?? [], id: \.self) { t in
                Button { Haptics.tap(); tag = t } label: {
                    if tag == t { Label("#" + t, systemImage: Theme.Icon.done) } else { Text("#" + t) }
                }
            }
        }
    }

    private var tagMenu: some View {
        Menu {
            tagChoices
        } label: {
            ThemedIcon(tag == nil ? Theme.Icon.filter : Theme.Icon.filterActive)
        }
        .accessibilityLabel(tag.map { String(localized: "Filter by tag, currently #\($0)") } ?? String(localized: "Filter by tag"))
    }

    // MARK: Search

    @ViewBuilder private var searchResults: some View {
        if let results, !results.isEmpty {
            // By kind, the kinds in the order of their best result (the hub ranks across kinds).
            let kinds = results.reduce(into: [String]()) { if !$0.contains($1.entry.kind) { $0.append($1.entry.kind) } }
            ForEach(kinds, id: \.self) { k in
                let these = results.filter { $0.entry.kind == k }
                Section {
                    ForEach(these) { r in
                        KBEntryLink(entry: r.entry, query: resultsFor) {
                            KBHitRow(result: r, query: resultsFor)
                        }
                        .accessibilityIdentifier("kb.hit")
                    }
                } header: { header(KBKind(rawValue: k)?.title ?? k, these.count) }
            }
        } else if results != nil {
            Section {
                ContentUnavailableView.search(text: resultsFor).listRowBackground(Color.clear)
            }
        } else if let searchError {
            Section { Label(searchError, systemImage: Theme.Icon.error).foregroundStyle(Theme.danger).font(Theme.Font.caption) }
        } else {
            Section { ProgressView().frame(maxWidth: .infinity).padding(.vertical, Theme.Space.xl) }.listRowBackground(Color.clear)
        }
    }

    private func scopedAPI() -> APIClient? {
        guard let api = model.api?.currentAssistantSettings() else { return nil }
        if !api.sameSettingsScope(as: listContext) {
            lists = [:]
            results = nil
            resultsFor = ""
            error = nil
            searchError = nil
        }
        listContext = api
        return api
    }

    private func search() async {
        let q = query.trimmingCharacters(in: .whitespaces)
        guard !q.isEmpty, let api = scopedAPI() else { results = nil; resultsFor = ""; searchError = nil; return }
        // Coming back from an entry the task runs again for the same text: keep what is shown.
        if q == resultsFor, results != nil { return }
        try? await Task.sleep(for: .milliseconds(300)) // typing
        guard !Task.isCancelled else { return }
        searchError = nil // the last search's error is not this one's: wait for this one (#3377)
        do {
            let found = try await api.kbFind(q)
            guard !Task.isCancelled, api.sameSettingsScope(as: model.api) else { return }
            results = found
            resultsFor = q
            searchError = nil
        } catch {
            guard !Task.isCancelled, api.sameSettingsScope(as: model.api), let shown = error.shown else { return }
            // The page shows results before an error: the last text's results stayed and hid it (#3377).
            results = nil
            resultsFor = ""
            searchError = shown
        }
    }

    private func load() async {
        guard let api = scopedAPI() else { return }
        let kind = kind
        do {
            let l: KBList
            if kind == .meetings {
                // One list with the recordings (#8731): both are read, and either failing fails the page.
                async let meetings = api.kbList(.meetings, tag: tag)
                async let recordings = api.kbList(.recordings, tag: tag)
                l = try await KBList.meetings(meetings, recordings: recordings)
            } else {
                l = try await api.kbList(kind, tag: tag)
            }
            guard !Task.isCancelled, api.sameSettingsScope(as: model.api) else { return }
            lists[kind] = l
            error = nil
            #if DEBUG
            // `-showKnowledgeDelete <slug>`: the question for deleting that project, up once the list loads (screenshots).
            if kind == .projects, !debugAsked, let slug = UserDefaults.standard.string(forKey: "showKnowledgeDelete") {
                debugAsked = true
                deletingProject = l.items.first { $0.id == slug }
            }
            #endif
        } catch {
            guard !Task.isCancelled, api.sameSettingsScope(as: model.api) else { return }
            self.error = error.shown
        }
    }
}
extension EnvironmentValues {
    @Entry var knowledgeSettingsAPI: APIClient?
    @Entry var kbSplitSelect: ((KBSplitSelection) -> Void)? = nil
    @Entry var kbSplitSelectedKey: String? = nil
}

/// Master-detail selection value for `KnowledgeView` on Duo/wide screens.
nonisolated struct KBSplitSelection: Hashable, Sendable {
    var entry: KBEntry
    var query: String?
}

/// A row that opens its entry: selects into the trailing split column when `DuoMasterDetail` is active,
/// or pushes on the page's stack on compact/folded screens.
struct KBEntryLink<Label: View>: View {
    @Environment(\.inDuoSplitMaster) private var inSplit
    @Environment(\.kbSplitSelect) private var splitSelect
    @Environment(\.kbSplitSelectedKey) private var selectedKey
    var entry: KBEntry
    var query: String? = nil
    @ViewBuilder var label: Label

    var body: some View {
        if inSplit, let splitSelect {
            let active = selectedKey == "\(entry.kind)/\(entry.id)"
            Button {
                Haptics.tap()
                splitSelect(KBSplitSelection(entry: entry, query: query))
            } label: {
                label
            }
            .buttonStyle(.plain)
            .listRowBackground(active ? Theme.accentTint : nil)
        } else {
            NavigationLink { KnowledgeDetailView(entry: entry, query: query) } label: { label }
        }
    }
}

/// The kinds as chips with their icon, all in sight: no sideways scroll view (the navigation stack can take one at the
/// top of a page for the page's own and inset it, docs/lessons/ios.md「`Layout` and components」, and Events was off the
/// edge). Chips that do not fit drop their icons, then go to a second row.
///
/// No chip changes width, so none moves when another kind is picked or a kind's list arrives (#7507, as the web since
/// #7434): they carry no count (each section under them says how many it holds), and the picked one's heavier title
/// takes no more room than the others.
struct KBKindBar: View {
    @Binding var kind: KBKind

    var body: some View {
        StyleAdaptiveView { filterChips } plain: { plain }
    }

    /// The BeautifulUI style: its filter chips, wrapping to a second row instead of scrolling sideways. No count either: a
    /// kind's count is known only once its list is read, when it is first picked, so its chip grew then and pushed the
    /// chips after it along or onto another row.
    private var filterChips: some View {
        FlowLayoutRow(spacing: Theme.Space.xs, lineSpacing: Theme.Space.sm) {
            ForEach(KBKind.listed) { k in
                BUIFilterChip(k.title, isActive: k == kind) {
                    Haptics.tap()
                    withAnimation(Theme.Motion.standard) { kind = k }
                }
                .accessibilityIdentifier("kb.kind." + k.rawValue)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var plain: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Theme.Space.s) { chips(icons: true, padding: Theme.Space.m) }
            HStack(spacing: Theme.Space.sm) { chips(icons: false, padding: Theme.Space.m) }
            HStack(spacing: Theme.Space.xs) { chips(icons: false, padding: Theme.Space.s) }
            FlowLayoutRow(spacing: Theme.Space.sm, lineSpacing: Theme.Space.s) { chips(icons: true, padding: Theme.Space.m) }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder private func chips(icons: Bool, padding: CGFloat) -> some View {
        ForEach(KBKind.listed) { k in
            let on = k == kind
            Button {
                Haptics.tap()
                withAnimation(Theme.Motion.standard) { kind = k }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    if icons { ThemedIcon(k.symbol).font(Theme.Font.captionStrong) }
                    // Every chip is as wide as its title in the picked weight, so picking one widens nothing.
                    Text(k.title).font(Theme.Font.secondaryStrong).hidden().accessibilityHidden(true)
                        .overlay { Text(k.title).font(on ? Theme.Font.secondaryStrong : Theme.Font.secondaryMedium) }
                }
                .lineLimit(1)
                .fixedSize()
                .padding(.horizontal, padding)
                .padding(.vertical, Theme.Space.s)
                .foregroundStyle(on ? Color.white : Color.primary)
                .background(on ? Theme.accent : Color.primary.opacity(0.06), in: .capsule)
                .contentShape(.capsule)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("kb.kind." + k.rawValue)
            .accessibilityAddTraits(on ? .isSelected : [])
        }
    }
}

/// One ranked entry: a kind tile carrying the importance, the name, its one-line state, then tags and when it changed.
struct KBRow: View {
    var entry: KBEntry

    var body: some View {
        HStack(alignment: .top, spacing: Theme.Space.m) {
            // A recording that stands for an imported meeting too (#8872): the app it came from in the corner.
            KBAvatar(entry: entry)
                .overlay(alignment: .bottomTrailing) {
                    if let imported = entry.imported { KBImportedBadge(imported: imported) }
                }
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                    // Two lines: documents and meetings are told apart by the end of their titles.
                    Text(entry.name).font(Theme.Font.heading).lineLimit(2)
                    Spacer(minLength: 4)
                    if let d = entry.updated, d.realDate != nil {
                        Text(WhenText.text(of: d)).font(Theme.Font.label).foregroundStyle(.tertiary).lineLimit(1).fixedSize()
                    }
                }
                if let line = entry.oneLine, !line.isEmpty {
                    Text(line).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(2)
                }
                // As many tags as fit whole (a cut "#Manage…" says nothing).
                ViewThatFits(in: .horizontal) {
                    badges(tags: 2)
                    badges(tags: 1)
                    badges(tags: 0)
                }
                .padding(.top, 1)
            }
        }
        .padding(.vertical, Theme.Space.xs)
        .accessibilityElement(children: .combine)
        .accessibilityValue(entry.imported?.notesTitle ?? "")
    }

    private func badges(tags: Int) -> some View {
        HStack(spacing: Theme.Space.sm) {
            // Notes and all-day recordings among meetings (#8731); meetings carry none.
            if let t = entry.recordingTag { KBPill(text: t) }
            // Its minutes or upload wait for the hub's recording module, which is off (#15214).
            if let t = entry.pausedTag { KBPill(text: t) }
            ImportanceBadge(importance: entry.importance)
            if let n = entry.topicPoints { KBPill(text: String(localized: "\(n) knowledge points")) }
            if let k = entry.projectKind { KBPill(text: k, tint: (entry.extra ?? "").hasPrefix("long") ? Theme.Hue.blue : nil) }
            if entry.relevance > 0 { KBPill(text: String(localized: "Relevance \(entry.relevance)"), tint: RelevanceMeter.tint(entry.relevance)) }
            ForEach((entry.tags ?? []).prefix(tags), id: \.self) { t in
                Text("#" + t).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1).fixedSize()
            }
        }
    }
}

/// A rounded tile: the kind's symbol, or a person's / chat's first character; tinted by importance.
struct KBAvatar: View {
    var entry: KBEntry
    var size: CGFloat = 36

    var body: some View {
        let tint = ImportanceBadge.color(entry.importance ?? "")
        let kind = KBKind(rawValue: entry.kind)
        ZStack {
            RoundedRectangle(cornerRadius: size * 0.28, style: .continuous).fill(tint.opacity(0.14))
            if kind == .people || kind == .chats, let c = entry.name.first(where: { !$0.isWhitespace && !"#@（(【[「『《〈\"'“‘".contains($0) }) { // i18n-ignore
                Text(String(c).uppercased()).font(.system(size: size * 0.42, weight: .semibold)).foregroundStyle(tint)
            } else {
                ThemedIcon(kind?.symbol ?? Theme.Icon.unchecked).font(.system(size: size * 0.4, weight: .semibold)).foregroundStyle(tint)
            }
        }
        .frame(width: size, height: size)
        .accessibilityHidden(true)
    }
}

struct ImportanceBadge: View {
    var importance: String?

    var body: some View {
        let p = importance ?? ""
        if !p.isEmpty {
            KBPill(text: p, tint: Self.color(p), bold: true)
                .accessibilityLabel("Importance \(p)")
        }
    }

    /// P0 red, P1 orange, P2 blue, P3 and unranked grey.
    static func color(_ p: String) -> Color {
        switch p {
        case "P0": Theme.needsYou
        case "P1": Theme.busy
        case "P2": Theme.Hue.blue
        default: Color.secondary
        }
    }
}

/// A small capsule: tinted text on a soft tint of the same color, or neutral.
struct KBPill: View {
    var text: String
    var tint: Color?
    var bold = false

    var body: some View {
        Text(text)
            .font(bold ? Theme.Font.labelHeavy.monospacedDigit() : Theme.Font.labelMedium.monospacedDigit())
            .lineLimit(1)
            .padding(.horizontal, Theme.Space.sm)
            .padding(.vertical, Theme.Space.xxs)
            .foregroundStyle(tint ?? Color.secondary)
            .background((tint ?? Color.primary).opacity(tint == nil ? 0.06 : 0.13), in: .capsule)
            .fixedSize()
    }
}

/// Relevance to the user (0–100): the color its pill takes.
enum RelevanceMeter {
    static func tint(_ value: Int) -> Color? {
        value >= 70 ? Theme.needsYou.opacity(0.9) : value >= 40 ? Theme.busy : nil
    }
}

/// One entry found by a search: its tile and name, then up to two lines with the matches highlighted.
struct KBHitRow: View {
    var result: KBResult
    var query: String

    var body: some View {
        let hits = Array((result.hits ?? []).prefix(2))
        HStack(alignment: .top, spacing: Theme.Space.m) {
            KBAvatar(entry: result.entry, size: 30)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                    Text(Self.marked(result.entry.name, query)).font(Theme.Font.secondaryStrong).lineLimit(1)
                    Spacer(minLength: 0)
                    if result.count > hits.count {
                        Text(result.count >= 99 ? String(localized: "99+ matches") : String(localized: "\(result.count) matches")).font(Theme.Font.label).foregroundStyle(.tertiary)
                            .lineLimit(1).fixedSize()
                    }
                }
                if hits.isEmpty, let line = result.entry.oneLine, !line.isEmpty {
                    Text(line).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(2)
                }
                ForEach(hits, id: \.self) { h in
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(h.source).font(Theme.Font.label).foregroundStyle(.tertiary).lineLimit(1)
                        Text(Self.marked(h.text, query)).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(2)
                    }
                }
            }
        }
        .padding(.vertical, Theme.Space.xxs)
    }

    /// The accent tint behind every word searched for (the hub matches lines with all the words).
    static func marked(_ text: String, _ query: String) -> AttributedString {
        var a = AttributedString(text)
        for q in query.split(whereSeparator: \.isWhitespace).map(String.init) where !q.isEmpty {
            var from = a.startIndex
            while from < a.endIndex, let r = a[from...].range(of: q, options: .caseInsensitive) {
                a[r].backgroundColor = Theme.accentTint
                a[r].foregroundColor = .primary
                from = r.upperBound
            }
        }
        return a
    }
}

#if os(iOS)
nonisolated enum KBProjectSectionMount {
    static func shows(kind: String, horizontalSizeClass: UserInterfaceSizeClass?) -> Bool {
        guard kind == KBKind.projects.rawValue else { return false }
        return horizontalSizeClass == .compact || horizontalSizeClass == .regular || horizontalSizeClass == nil
    }
}
#endif

struct KnowledgeDetailView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shownAsSheet) private var shownAsSheet
    @Environment(\.dismiss) private var dismiss
    /// An Agent this page opens, pushed over it with Back to it (#12006).
    @State private var pushedAgent: SessionKey?
    @Environment(\.knowledgeSettingsAPI) private var inheritedAPI
    @State private var capturedAPI: APIClient?
    @State private var projectMemoryRefreshToken = 0
    @State private var projectPageMounted = false
    @Environment(\.openURL) private var openURL
    var entry: KBEntry
    /// Opened from a search: the places it was found come first.
    var query: String? = nil
    @State private var detail: KBDetailResponse?
    /// A chat's Inbox items as the page draws them (#15356), worked out once per read.
    @State private var chatInbox: KBChatInbox.Page?
    /// Precomputed read-only recording minutes and transcript sentences (`kind == "recordings"`, P4).
    @State private var recordingSummary: RecordingMinutesCards.Summary?
    @State private var recordingSentences: [RecordingSentence] = []
    @State private var litSentence: Int?
    #if os(iOS)
    @State private var safariTarget: ArtifactSafariTarget?
    @State private var viewingArtifact: RecordingArtifact?
    @State private var viewingPhoto: MeetingPhotoItem?
    @State private var litArtifact: Int?
    @State private var artifactWatchOwner = UUID()
    @State private var watchedRecording: UUID?
    /// The meeting whose Persona role this page follows (`HubMeetingAttendance`, #28480).
    @State private var watchedAttendance: UUID?
    @Environment(\.scenePhase) private var scenePhase
    @Environment(\.tabIsActive) private var tabIsActive
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @Environment(\.inDuoSplitDetail) private var inSplitDetail
    @Environment(\.dismissDuoSplitDetail) private var dismissSplitDetail
    #endif
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var error: String?
    @State private var allMatches = false
    @State private var allMoments = false
    @State private var link: LinkTarget?
    @State private var editing = false
    @State private var newAgent = false
    @State private var showRecent = false
    @State private var allLog = false
    @State private var openKinds: Set<String> = []
    @State private var factsEditor = false
    /// A topic's point open in its sheet.
    @State private var openPoint: KBOpenPoint?
    @State private var pushedEntry: KBEntry?
    /// The link the user asked to remove, while the question is up.
    @State private var unlinking: KBRelationship?
    /// The row hidden while its removal is written and checked (`kind/id`).
    @State private var hiddenLink: String?
    @State private var removedLinks: [KBRemovedLink] = []
    @State private var changingLink: String?
    @State private var relationshipRevision = 0
    @State private var confirmingDeleteRecording = false
    #if DEBUG
    @State private var debugDay: KBMatch?
    @State private var debugOpened = false
    #endif

    /// `-showKnowledgeLower YES`: the header and Agents left out, so a screenshot reaches the timeline and what follows.
    #if DEBUG
    static var debugLower: Bool { UserDefaults.standard.bool(forKey: "showKnowledgeLower") }
    #else
    static let debugLower = false
    #endif

    /// Timeline lines shown before Show All.
    static let logShown = 6
    /// Related entries of one kind shown before All.
    static let linksShown = 4
    /// Search matches shown before Show All.
    static let matchesShown = 5

    /// An Agent of this project, or one started from it: pushed over this page, as any page opens one it links to (#12006).
    private func openAgent(_ key: SessionKey) {
        model.openInPage(key, push: pageAgentPush(inSheet: shownAsSheet) { pushedAgent = $0 })
    }

    var body: some View {
        ScrollViewReader { proxy in
            listBody(proxy: proxy)
        }
    }

    private func listBody(proxy: ScrollViewProxy) -> some View {
        List {
            if !Self.debugLower {
                Section { header }
                    .listRowBackground(Color.clear)
                    .listRowInsets(EdgeInsets(top: 4, leading: 4, bottom: 8, trailing: 4))
            }
            if let d = detail?.detail {
                if let query, let matches = detail?.matches { found(matches, query: query, chat: d.kind == KBKind.chats.rawValue ? d.id : nil) }
                if let facts = ItemFacts(kind: d.kind, meta: d.meta), !facts.isEmpty { factsSection(facts) }
                // A recording the hub holds back while its recording module is off (#15214): said, with nothing to tap.
                if d.kind == KBKind.recordings.rawValue, d.paused?.isModuleOff == true {
                    Section { RecordingPausedNote() }
                }
                if let recMeta = d.recordingMeta {
                    KBRecordingMetaSection(meta: recMeta, recording: recordingUUID)
                }
                // A recording that stands for an imported meeting too (#8872): its notes in the app, opened in this one.
                if let imported = d.importedMeeting {
                    Section {
                        KBImportedNotesButton(imported: imported) { url in
                            if model.assistantMain ?? model.assistantCurrent != nil { link = LinkTarget(url: url) } else { openURL(url) }
                        }
                    }
                }
                #if os(iOS)
                if d.kind == KBKind.recordings.rawValue, let recID = recordingUUID {
                    if let recordingSummary {
                        RecordingMinutesReadOnlySummary(
                            recording: recID,
                            entryTitle: shown.name,
                            summary: recordingSummary,
                            trimmed: d.recordingMeta?.isTrimmed == true,
                            show: { jumpToSentence($0, proxy: proxy) },
                            onJumpArtifact: { jumpToArtifact($0, proxy: proxy) },
                            onOpenArtifactURL: openArtifactURL
                        )
                    }
                    RecordingPhotosListSection(recording: recID, api: recordingMediaAPI) { viewingPhoto = $0 }
                    RecordingArtifactsListSection(
                        recording: recID,
                        highlightedArtifact: litArtifact,
                        trimmed: d.recordingMeta?.isTrimmed == true,
                        api: recordingMediaAPI,
                        onOpenURL: openArtifactURL
                    ) { viewingArtifact = $0 }
                    KBRecordingTranscriptSection(sentences: recordingSentences, lit: litSentence)
                }
                #endif
                if !Self.debugLower, let agents = detail?.agents, !agents.isEmpty {
                    Section {
                        ForEach(agents) { s in
                            Button { openAgent(s.key) } label: {
                                SessionRow(session: s, machine: model.machine(s.machineRef), preferHerdrTabName: model.prefersHerdrTabName(for: s))
                            }
                            .buttonStyle(.plain)
                        }
                    } header: { sectionHeader(String(localized: "Agents on This Project"), agents.count) }
                }
                // A chat's Inbox items (#15356): none, nothing drawn.
                if let inbox = chatInbox, opensInbox { KBChatInboxSection(page: inbox, open: openInboxItem) }
                if let log = d.log, !log.isEmpty { timeline(log) }
                KBFactsSection(facts: KBFacts.text(d.meta), edit: { factsEditor = true }, delete: { Task { await deleteFacts() } })
                #if os(iOS)
                if KBProjectSectionMount.shows(kind: d.kind, horizontalSizeClass: horizontalSizeClass) {
                    KBProjectLessonsSection(
                        projectID: d.id,
                        refreshToken: projectMemoryRefreshToken,
                        pageMounted: projectPageMounted,
                        tabActive: tabIsActive,
                        sceneActive: VisibleScenePolicy.permits(scenePhase)
                    )
                    KBProjectMemorySection(
                        projectID: d.id,
                        refreshToken: projectMemoryRefreshToken,
                        pageMounted: projectPageMounted,
                        tabActive: tabIsActive,
                        sceneActive: VisibleScenePolicy.permits(scenePhase)
                    )
                }
                #endif
                // Empty once the header's parts are taken out (a summary that is just the one line): no blank card.
                // A topic's summary is written from its points (docs/assistant/knowledge.md "Topics"): the points instead.
                if d.kind == KBKind.topics.rawValue {
                    KBTopicPointsSections(detail: d) { p in
                        openPoint = KBOpenPoint(point: p, links: d.links ?? [], crumbs: [shown.name] + (p.path ?? []))
                    }
                } else if !showsStructuredRecordingMinutes(d), let sum = d.summary, case let profile = Self.profile(sum, oneLine: shown.oneLine), !profile.isEmpty {
                    Section("Profile") {
                        Markdown(SingleTildeEscape.apply(Links.markdown(MathMarkdown.rewrite(profile)))).markdownTheme(.persona).readingContent().textSelection(.enabled)
                            .textLookupSurface("knowledge")
                            .padding(.vertical, Theme.Space.sm)
                    }
                }
                if let into = d.meta?["merged_into"]?.string, !into.isEmpty { mergedSection(into) }
                if let moments = d.moments, !moments.isEmpty { momentsSection(moments) }
                links(d)
                KBRemovedLinksSection(rows: removedLinks, changingLink: changingLink) { relationship in
                    Task { await allowAgain(relationship) }
                }
                if let recent = d.recent, !recent.isEmpty {
                    Section {
                        DisclosureSection(isExpanded: $showRecent) {
                            // A row an Inbox item holds opens that item (#15356).
                            KBRecentText(text: recent, pieces: opensInbox ? chatInbox?.pieces : nil, open: openInboxItem)
                        } label: {
                            Label("Messages from the Last 7 Days", systemImage: Theme.Icon.conversation)
                        }
                    }
                }
                Section {
                    HStack(alignment: .center, spacing: Theme.Space.s) {
                        Text(d.path).font(Theme.Font.code).foregroundStyle(.secondary).textSelection(.enabled)
                        Spacer(minLength: Theme.Space.xs)
                        #if os(iOS)
                        if horizontalSizeClass == .regular {
                            Button {
                                UIPasteboard.general.string = d.path
                                Haptics.success()
                                model.toast = Toast(String(localized: "Copied folder path"), style: .success)
                            } label: {
                                ThemedIcon(Theme.Icon.copy)
                                    .font(Theme.Font.secondary)
                                    .foregroundStyle(Theme.accent)
                                    .tapTargetFrame()
                            }
                            .buttonStyle(.plain)
                            .accessibilityLabel("Copy Folder Path")
                            .accessibilityIdentifier("kb.copyPath")
                        }
                        #endif
                    }
                } header: {
                    Text("Folder [Task Views 52daa7]")
                } footer: {
                    Text("Persona, the AI twin and the agents on your computers can all read this folder directly.")
                }
            } else if let error {
                Section { Label(error, systemImage: Theme.Icon.error).foregroundStyle(Theme.danger).font(Theme.Font.caption) }
            } else {
                Section { ProgressView().frame(maxWidth: .infinity).padding(.vertical, Theme.Space.xl) }.listRowBackground(Color.clear)
            }
        }
        .listStyle(.insetGrouped)
        .themedPage()
        #if os(iOS)
        .duoSplitDetailChrome(
            active: inSplitDetail,
            title: KBKind(rawValue: entry.kind)?.title ?? "",
            surfaceColor: Theme.groupedPage,
            reservesTopInset: false
        ) {
            if inSplitDetail {
                DuoGlassCircleButton(
                    symbol: Theme.Icon.label,
                    label: String(localized: "Tag"),
                    id: "kb.detail.tag"
                ) {
                    editing = true
                }
                if horizontalSizeClass == .regular {
                    kbDetailMoreMenu(glass: true)
                }
            }
        }
        #else
        .detailTitle(KBKind(rawValue: entry.kind)?.title ?? "")
        .navigationBarTitleDisplayMode(.inline)
        #endif
        .pageToolbar {
            #if os(iOS)
            if !inSplitDetail {
                ToolbarItem(placement: .topBarTrailing) {
                    Button { editing = true } label: { Label("Tag", systemImage: Theme.Icon.label) }
                        .accessibilityLabel("Tag")
                }
                if horizontalSizeClass == .regular {
                    ToolbarItem(placement: .topBarTrailing) {
                        kbDetailMoreMenu
                    }
                }
            }
            #else
            ToolbarItem(placement: .topBarTrailing) {
                Button { editing = true } label: { Label("Tag", systemImage: Theme.Icon.label) }
                    .accessibilityLabel("Tag")
            }
            #endif
        }
        #if os(iOS)
        .accessibleConfirmationDialog(
            String(localized: "Delete This Recording?"),
            isPresented: $confirmingDeleteRecording,
            titleVisibility: .visible,
            hasCancel: true
        ) {
            Button(String(localized: "Delete"), role: .destructive) {
                Task { await deleteRecording() }
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("This recording and its transcript will be removed from Knowledge.")
        }
        #endif
        .sheet(item: $link) { t in
            if let key = model.assistantMain ?? model.assistantCurrent { LinkSheet(target: t, key: key) }
        }
        .sheet(isPresented: $editing) {
            KBTagEditor(entry: shown) { await load() }
                .environment(\.knowledgeSettingsAPI, capturedAPI)
        }
        .sheet(item: $openPoint) { p in
            KBPointSheet(point: p.point, links: p.links, crumbs: p.crumbs) { e in pushedEntry = e }
        }
        .navigationDestination(item: $pushedEntry) { e in KnowledgeDetailView(entry: e) }
        .pushedAgentChat($pushedAgent)
        .sheet(item: $unlinking) { relationship in
            KBRemoveLinkSheet(relationship: relationship) { lockLists in
                Task { await unlink(relationship, lockLists: lockLists) }
            }
        }
        .sheet(isPresented: $factsEditor) {
            KBFactsEditor(name: shown.name, initial: KBFacts.text(detail?.detail.meta)) { text in
                try await saveFacts(text)
            } delete: {
                Task { await deleteFacts() }
            }
        }
        #if DEBUG
        // `-showKnowledgeDay YES` with `-showKnowledgeEntry chats/<id> -showKnowledgeSearch <text>`: the day of the
        // first message found, opened at it (screenshots).
        .navigationDestination(item: $debugDay) { m in
            KBDayView(chat: entry.id, chatName: shown.name, day: m.day ?? "", focus: m.n, query: query ?? "")
        }
        .onChange(of: detail?.matches) {
            guard UserDefaults.standard.bool(forKey: "showKnowledgeDay"), debugDay == nil, entry.kind == KBKind.chats.rawValue else { return }
            debugDay = detail?.matches?.first(where: { $0.day != nil })
        }
        #endif
        .sheet(isPresented: $newAgent) {
            NewChatView(initialPrompt: agentPrompt) { s in
                newAgent = false
                openAgent(s.key)
            }
        }
        .task { await load() }
        .environment(\.knowledgeSettingsAPI, capturedAPI)
        #if os(iOS)
        .environment(\.recordingMediaAPI, recordingMediaAPI)
        .sheet(item: $safariTarget) { target in ArtifactSafariSheet(url: target.url) }
        .fullScreenCover(item: $viewingArtifact) { artifact in
            if let recID = recordingUUID {
                MeetingArtifactViewer(recording: recID, artifact: artifact, api: recordingMediaAPI)
            }
        }
        .fullScreenCover(item: $viewingPhoto) { item in
            if let recID = recordingUUID {
                MeetingPhotoViewer(recording: recID, item: item, api: recordingMediaAPI)
            }
        }
        .onAppear { projectPageMounted = true }
        .onDisappear {
            projectPageMounted = false
            stopWatchingRecording()
        }
        // Back in front: a switch made meanwhile on the web page or the Feishu card shows (the socket's hello does too).
        // The project sections gate this by visibility: a hidden page only records the refresh for its next visit.
        .onChange(of: scenePhase) { _, phase in
            if phase == .active {
                // Foreground reads come from the sections' sceneActive visibility transition.
                if let id = watchedAttendance { Task { await HubMeetingAttendance.shared.refresh(id) } }
            }
        }
        .onChange(of: model.hubHellos) { _, _ in
            projectMemoryRefreshToken += 1
        }
        #endif
        .refreshable {
            projectMemoryRefreshToken += 1
            await load()
        }
    }

    // MARK: Header

    private var header: some View {
        let e = shown
        return VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(alignment: .center, spacing: Theme.Space.m) {
                KBAvatar(entry: e, size: 48)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text(e.name).font(Theme.Font.title).lineLimit(3)
                    HStack(spacing: Theme.Space.sm) {
                        ImportanceBadge(importance: e.importance)
                        if let k = e.projectKind { KBPill(text: String(localized: "\(k) project"), tint: (e.extra ?? "").hasPrefix("long") ? Theme.Hue.blue : nil) }
                        if let n = e.topicPoints { KBPill(text: String(localized: "\(n) knowledge points")) }
                        if let st = projectStatus { KBPill(text: st) }
                        if e.relevance > 0 { KBPill(text: String(localized: "Relevance \(e.relevance)"), tint: RelevanceMeter.tint(e.relevance)) }
                    }
                }
            }
            #if os(iOS)
            .padding(.trailing, inSplitDetail ? Theme.Size.box80 + Theme.Space.m : 0)
            #endif
            if let line = e.oneLine, !line.isEmpty {
                Text(line).font(Theme.Font.body).foregroundStyle(.primary.opacity(0.85)).fixedSize(horizontal: false, vertical: true)
            }
            if let tags = e.tags, !tags.isEmpty {
                FlowLayoutRow(spacing: 6, lineSpacing: 6) {
                    ForEach(tags, id: \.self) { t in KBPill(text: "#" + t) }
                }
            }
            HStack(spacing: Theme.Space.m) {
                Button { Task { await ask() } } label: {
                    // White on the prominent fill: the symbol took the tint and vanished into the blue.
                    Label("Ask Persona", systemImage: Theme.Icon.ai).lineLimit(1).frame(maxWidth: Self.buttonsFill)
                        .foregroundStyle(.white)
                }
                .themedButton(prominent: true)
                if entry.kind == KBKind.projects.rawValue {
                    Button { newAgent = true } label: {
                        Label("Start Agent", systemImage: Theme.Icon.newConversation).lineLimit(1).frame(maxWidth: Self.buttonsFill)
                    }
                    .themedButton()
                }
            }
            .controlSize(Self.buttonsSize)
            .padding(.top, Theme.Space.xxs)
        }
    }

    // The two buttons share the row, at the large size.
    private static let buttonsFill: CGFloat? = .infinity
    private static let buttonsSize = ControlSize.large

    /// A project's status when it is not the usual Active.
    private var projectStatus: String? {
        guard entry.kind == KBKind.projects.rawValue, let st = detail?.detail.meta?["status"]?.string ?? entry.extra?.components(separatedBy: " · ").last else { return nil }
        switch st {
        case "paused": return String(localized: "Pause")
        case "done": return String(localized: "Done [Task Sheets f28461]")
        case "ignored": return String(localized: "Not a Project")
        case "merged": return String(localized: "Merged")
        default: return nil
        }
    }

    private func sectionHeader(_ title: String, _ count: Int) -> some View {
        HStack(spacing: Theme.Space.sm) {
            Text(title)
            Text("\(count)").foregroundStyle(Color.secondary.opacity(0.7)).monospacedDigit()
        }
    }

    // MARK: Moments

    /// Posts in Moments about this project (the hub finds them by the project's keywords and has the model keep the
    /// ones really about it): who, when, comments, how it bears on the project; open one for the text and comments.
    private func momentsSection(_ moments: [KBMomentRef]) -> some View {
        let shownMoments = allMoments ? moments : Array(moments.prefix(Self.linksShown))
        return Section {
            ForEach(shownMoments) { m in
                NavigationLink { KBMomentView(ref: m) } label: { KBMomentRow(moment: m) }
                    .accessibilityIdentifier("kb.moment")
            }
            if moments.count > Self.linksShown {
                // Show All N / Show Less (3.10.1 `.all`, #23900).
                Button { withAnimation(Theme.Motion.standard) { allMoments.toggle() } } label: {
                    DisclosureLabel(kind: .all(moments.count), open: allMoments)
                }
                .accessibilityValue(allMoments ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
            }
        } header: { sectionHeader(String(localized: "Related \(KBMoments.feedName(moments))"), moments.count) }
    }

    /// A project merged into another (same work under two names): where it went.
    private func mergedSection(_ into: String) -> some View {
        Section {
            NavigationLink {
                KnowledgeDetailView(entry: KBEntry(kind: KBKind.projects.rawValue, id: into, name: into, relevance: 0))
            } label: {
                Label("Merged into Another Project", systemImage: Theme.Icon.link).lineLimit(1)
            }
        } footer: {
            Text("This is the same thing as another project, so its timeline, chats and people were moved there. This shows how it looked before the merge.")
        }
    }

    // MARK: Facts

    /// A doc's, meeting's or event's when and link: the document opens in the app (CLAUDE.md「Links open inside the app」).
    private func factsSection(_ f: ItemFacts) -> some View {
        Section {
            if let at = f.at {
                LabeledContent(f.whenLabel) {
                    Text(ItemFacts.format(at)).monospacedDigit().lineLimit(1)
                }
            }
            if let url = f.url {
                Button {
                    if model.assistantMain ?? model.assistantCurrent != nil { link = LinkTarget(url: url) } else { openURL(url) }
                } label: {
                    Label(f.openLabel, systemImage: Theme.Icon.openDocument).lineLimit(1)
                }
                .accessibilityIdentifier("kb.openLink")
            }
        }
    }

    // MARK: Found

    /// Where the search is in this entry: each place with what is around it; a message opens its day at it.
    @ViewBuilder private func found(_ matches: [KBMatch], query: String, chat: String?) -> some View {
        let shownMatches = allMatches ? matches : Array(matches.prefix(Self.matchesShown))
        Section {
            if matches.isEmpty {
                // Found by its name, or in a part of it the page shows below.
                Text("“\(query)” in names or profiles").font(Theme.Font.secondary).foregroundStyle(.secondary)
            }
            ForEach(shownMatches) { m in
                if let chat, let day = m.day {
                    NavigationLink {
                        KBDayView(chat: chat, chatName: shown.name, day: day, focus: m.n, query: query)
                    } label: { KBMatchRow(match: m, query: query) }
                    .accessibilityIdentifier("kb.match")
                } else {
                    KBMatchRow(match: m, query: query)
                }
            }
            if matches.count > Self.matchesShown {
                Button { withAnimation(Theme.Motion.standard) { allMatches.toggle() } } label: {
                    DisclosureLabel(kind: .all(matches.count), open: allMatches)
                }
                .accessibilityValue(allMatches ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
            }
        } header: {
            HStack(spacing: Theme.Space.sm) {
                Text("Search “\(query)”")
                Text(matches.count >= 40 ? "40+" : "\(matches.count)").foregroundStyle(Color.secondary.opacity(0.7)).monospacedDigit()
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("kb.matches")
        }
    }

    // MARK: Timeline

    /// Newest first, a dot and a rail down the left, when and from where above each line.
    @ViewBuilder private func timeline(_ log: [String]) -> some View {
        let lines = log.reversed().map(KBLogLine.init)
        let shownLines = allLog ? lines : Array(lines.prefix(Self.logShown))
        Section {
            ForEach(Array(shownLines.enumerated()), id: \.offset) { i, l in
                KBTimelineRow(line: l, first: i == 0, last: i == shownLines.count - 1 && (allLog || lines.count <= Self.logShown))
                    .listRowSeparator(.hidden)
                    .listRowInsets(EdgeInsets(top: 0, leading: 16, bottom: 0, trailing: 16))
            }
            if lines.count > Self.logShown {
                Button { withAnimation(Theme.Motion.standard) { allLog.toggle() } } label: {
                    DisclosureLabel(kind: .all(lines.count), open: allLog)
                }
                .accessibilityValue(allLog ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
                .listRowSeparator(.hidden)
            }
        } header: { sectionHeader(String(localized: "Timeline [Knowledge View f1241a]"), lines.count) }
    }

    // MARK: Related

    /// Related entries by kind (projects, chats, people…), a few each with All for the rest; then the code directories.
    @ViewBuilder private func links(_ d: KBDetail) -> some View {
        let links = (d.links ?? []).filter { $0.kind + "/" + $0.id != hiddenLink }
        let dirs = d.meta?["dirs"]?.array?.compactMap(\.string) ?? []
        let byKind = Dictionary(grouping: links, by: \.kind)
        ForEach(KBKind.allCases) { k in
            if let group = byKind[k.rawValue], !group.isEmpty {
                let open = openKinds.contains(k.rawValue)
                Section {
                    ForEach(open ? group : Array(group.prefix(Self.linksShown))) { e in
                        linkRow(e, removal: KBRelationship.removal(d, name: shown.name, linked: e))
                    }
                    if group.count > Self.linksShown {
                        Button {
                            withAnimation(Theme.Motion.standard) {
                                if open { openKinds.remove(k.rawValue) } else { openKinds.insert(k.rawValue) }
                            }
                        } label: {
                            DisclosureLabel(kind: .all(group.count), open: open)
                        }
                        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
                    }
                } header: { sectionHeader(String(localized: "Linked \(k.title)"), group.count) }
            }
        }
        if !dirs.isEmpty {
            Section {
                ForEach(dirs, id: \.self) { dir in
                    Label {
                        Text(dir).font(Theme.Font.secondary.monospaced()).lineLimit(1).truncationMode(.head)
                    } icon: {
                        ThemedIcon(Theme.Icon.folder).foregroundStyle(.secondary)
                    }
                }
            } header: { sectionHeader(String(localized: "Code Folders"), dirs.count) }
        }
    }

    /// A related entry; one held in this entry's own list can also be taken off it (swipe, or touch and hold).
    @ViewBuilder private func linkRow(_ e: KBEntry, removal: KBRelationship?) -> some View {
        let row = NavigationLink { KnowledgeDetailView(entry: e) } label: { KBLinkRow(entry: e) }
        if let removal {
            row
                .swipeActions(edge: .trailing) {
                    Button { unlinking = removal } label: { Label("Remove Link", systemImage: Theme.Icon.clear) }
                        .tint(Theme.danger).disabled(changingLink != nil)
                }
                .contextMenu {
                    Button(role: .destructive) { unlinking = removal } label: { Label("Remove Link", systemImage: Theme.Icon.clear) }
                        .disabled(changingLink != nil)
                }
                .accessibilityAction(named: Text("Remove Link")) {
                    if changingLink == nil { unlinking = removal }
                }
        } else {
            row
        }
    }

    // MARK: Corrections

    /// Saves the confirmed facts, shows them at once, then reads the entry back.
    private func saveFacts(_ text: String) async throws {
        guard let api = capturedAPI else { return }
        try await api.kbCorrect(entry.kind, id: entry.id, KBCorrection(pinned: text))
        if let detail { self.detail = KBFacts.with(text, in: detail) }
        await load()
    }

    /// Deletes the confirmed facts at once; Undo writes them back.
    private func deleteFacts() async {
        guard let api = capturedAPI, let before = detail else { return }
        let old = KBFacts.text(before.detail.meta)
        guard !old.isEmpty else { return }
        detail = KBFacts.with("", in: before)
        do {
            try await api.kbCorrect(entry.kind, id: entry.id, KBCorrection(pinned: ""))
        } catch {
            if let now = detail { detail = KBFacts.with(old, in: now) }
            model.show(error)
            return
        }
        Haptics.success()
        model.toast = Toast(String(localized: "Confirmed facts deleted"), style: .success,
                            action: Toast.Action(title: String(localized: "Undo")) { Task { await restoreFacts(old) } })
        await load()
    }

    private func restoreFacts(_ old: String) async {
        guard let api = capturedAPI else { return }
        if let now = detail { detail = KBFacts.with(old, in: now) }
        do { try await api.kbCorrect(entry.kind, id: entry.id, KBCorrection(pinned: old)) } catch { model.show(error) }
        await load()
    }

    #if os(iOS)
    private var kbDetailMoreMenu: some View { kbDetailMoreMenu(glass: false) }

    private func kbDetailMoreMenu(glass: Bool) -> some View {
        Menu {
            Button {
                UIPasteboard.general.string = KBEntry.deepLinkURL(kind: entry.kind, id: entry.id)
                Haptics.success()
                model.toast = Toast(String(localized: "Copied link"), style: .success)
            } label: {
                Label("Copy Link", systemImage: Theme.Icon.link)
            }
            .accessibilityIdentifier("kb.copyLink")
            if let folderPath = detail?.detail.path, !folderPath.isEmpty {
                Button {
                    UIPasteboard.general.string = folderPath
                    Haptics.success()
                    model.toast = Toast(String(localized: "Copied folder path"), style: .success)
                } label: {
                    Label("Copy Folder Path", systemImage: Theme.Icon.copy)
                }
            }
            if entry.kind == KBKind.recordings.rawValue, RecordingModule.allowance.offersWrites {
                Divider()
                Button(role: .destructive) {
                    confirmingDeleteRecording = true
                } label: {
                    Label("Delete Recording", systemImage: Theme.Icon.delete)
                }
                .accessibilityIdentifier("kb.detail.deleteRecording")
            }
        } label: {
            if glass {
                DuoGlassCircleLabel(symbol: Theme.Icon.more)
            } else {
                ToolbarIcon(Theme.Icon.more)
            }
        }
        .accessibilityLabel("More")
        .accessibilityIdentifier("kb.detail.more")
    }

    private func deleteRecording() async {
        if let recID = recordingUUID, RecordingLibrary.shared.entry(recID) != nil {
            if let message = RecordingDeletion.run(recID) {
                Haptics.error()
                model.toast = Toast(message, style: .error)
            } else {
                Haptics.success()
                model.toast = Toast(String(localized: "Recording deleted"), style: .success)
                if inSplitDetail { dismissSplitDetail?() } else { dismiss() }
            }
            return
        }
        guard let api = recordingMediaAPI ?? capturedAPI else { return }
        do {
            _ = try await api.request("DELETE", "/api/v1/kb/recordings/\(APIClient.kbID(entry.id))")
            Haptics.success()
            model.toast = Toast(String(localized: "Recording deleted"), style: .success)
            if inSplitDetail { dismissSplitDetail?() } else { dismiss() }
        } catch {
            Haptics.error()
            model.toast = Toast(error.shown ?? error.localizedDescription, style: .error)
        }
    }
    #endif

    /// Hide the row immediately. Both readbacks decide the outcome, even if the write reported an error.
    /// Check Again keeps the original choice and only reads.
    private func unlink(_ relationship: KBRelationship, lockLists: Bool, checkOnly: Bool = false) async {
        guard let api = capturedAPI, changingLink == nil else { return }
        let key = relationship.id
        changingLink = key
        relationshipRevision += 1
        if !checkOnly { hiddenLink = key }
        defer {
            hiddenLink = nil
            changingLink = nil
        }
        var writeError: Error?
        if !checkOnly {
            let target = relationship.target
            do {
                try await api.kbCorrect(target.kind, id: target.id, relationship.removalUpdate(lockLists: lockLists))
            } catch { writeError = error }
        }
        async let current = api.kbReadback(relationship.first, query: query)
        async let other = api.kbReadback(relationship.second)
        let (currentRead, otherRead) = await (current, other)
        let first = currentRead.response
        let second = otherRead.response
        if let first, KBRelationship.matches(first.detail, relationship.first) { showDetail(first) }
        if relationship.removalConfirmed(first?.detail, second?.detail, lockLists: lockLists) {
            Haptics.success()
            model.toast = Toast(String(localized: "Link removed"), style: .success)
            return
        }
        Haptics.error()
        let reason = { (e: Error) in e.shown ?? e.localizedDescription }
        let readError = currentRead.error ?? otherRead.error
        if readError == nil, let writeError, let first, let second,
           KBRelationship.matches(first.detail, relationship.first), KBRelationship.matches(second.detail, relationship.second) {
            model.toast = Toast(String(localized: "Couldn't remove the link: \(reason(writeError))"), style: .error,
                                action: Toast.Action(title: String(localized: "Try Again")) {
                Task { await unlink(relationship, lockLists: lockLists) }
            })
        } else {
            let message = readError.map { String(localized: "Couldn't confirm the link was removed: \(reason($0))") }
                ?? String(localized: "Couldn't confirm the link was removed. The hub may need an update.")
            model.toast = Toast(message, style: .error,
                                action: Toast.Action(title: String(localized: "Check Again")) {
                Task { await unlink(relationship, lockLists: lockLists, checkOnly: true) }
            })
        }
    }

    private func allowAgain(_ relationship: KBRelationship) async {
        guard let api = capturedAPI, changingLink == nil, removedLinks.contains(where: { $0.id == relationship.id }) else { return }
        changingLink = relationship.id
        relationshipRevision += 1
        defer { changingLink = nil }
        let target = relationship.target
        do {
            try await api.kbCorrect(target.kind, id: target.id, relationship.allowanceUpdate)
            let current = relationship.first
            let response = try await api.kbDetail(current.kind, id: current.id, query: query)
            guard relationship.allowanceConfirmed(response.detail) else {
                Haptics.error()
                model.toast = Toast(String(localized: "Couldn't confirm this link can be made again."), style: .error)
                return
            }
            showDetail(response)
            Haptics.success()
            model.toast = Toast(String(localized: "Persona can link these entries again"), style: .success)
        } catch {
            Haptics.error()
            let reason = error.shown ?? error.localizedDescription
            model.toast = Toast(String(localized: "Couldn't allow the link again: \(reason)"), style: .error)
        }
    }

    /// The profile without what the header already shows: its title, the one line, the tags line of a person's
    /// generated profile (「重要级 P0 · 与我相关性 95 · …」).
    static func profile(_ md: String, oneLine: String?) -> String {
        let one = oneLine?.trimmingCharacters(in: .whitespaces) ?? ""
        return dropTitle(md).components(separatedBy: "\n").filter { line in
            let t = line.trimmingCharacters(in: .whitespaces)
            return !(t.hasPrefix("重要级 ") && t.contains("相关性")) && (one.isEmpty || t != one) // i18n-ignore
        }
        .joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    static func dropTitle(_ md: String) -> String {
        guard md.hasPrefix("# ") else { return md }
        return md.split(separator: "\n", maxSplits: 1, omittingEmptySubsequences: false).dropFirst().joined(separator: "\n")
    }

    /// The entry as last loaded (a linked row or a search hit starts with only its name or id).
    private var shown: KBEntry { Self.shown(entry, detail: detail) }

    nonisolated static func shown(_ entry: KBEntry, detail: KBDetailResponse?) -> KBEntry {
        guard let m = detail?.detail.meta else { return entry }
        var e = entry
        if let n = m["name"]?.string ?? m["title"]?.string, !n.isEmpty { e.name = n }
        if let i = m["importance"]?.string { e.importance = i }
        if let r = m["relevance"]?.int { e.relevance = r }
        if let t = m["tags"]?.array { e.tags = t.compactMap(\.string) }
        if let l = m["one_line"]?.string ?? m["note"]?.string, !l.isEmpty { e.oneLine = l }
        if e.kind == KBKind.projects.rawValue, let k = m["kind"]?.string { e.extra = k + " · " + (m["status"]?.string ?? "active") }
        if e.kind == KBKind.topics.rawValue, let n = m["points"]?.int { e.extra = String(n) }
        return e
    }

    private var context: ContextRef { Self.contextRef(entry, detail: detail) }

    /// The entry as context for the agent: Hand to AI and Ask Persona here, and the composer's Add as Context › Knowledge
    /// Note… (#3721), whose block leads back here (`persona://kb/<kind>/<id>`). Its summary (else its line), the latest of
    /// its timeline and where it is in the knowledge base.
    static func contextRef(_ entry: KBEntry, detail: KBDetailResponse?, link: Bool = false) -> ContextRef {
        let kindTitle = KBKind(rawValue: entry.kind)?.title ?? ""
        var text = detail?.detail.summary ?? entry.oneLine ?? ""
        if let log = detail?.detail.log, !log.isEmpty { text += "\n\n时间线（最近）：\n" + log.suffix(10).joined(separator: "\n") } // i18n-ignore
        if let path = detail?.detail.path { text += "\n\n知识库目录：\(path)" } // i18n-ignore
        let url = link ? "persona://kb/\(entry.kind)/\(entry.id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? entry.id)" : ""
        return ContextRef(kind: "context", title: "\(kindTitle) · \(shown(entry, detail: detail).name)", url: url, text: text)
    }

    private var agentPrompt: String {
        context.xml + "\n\n"
    }

    private func ask() async {
        let prompt = context.xml + "\n\n说说「\(shown.name)」现在怎么样了：最新进展、在等我的事、接下来该做什么，能替我处理的先处理。" // i18n-ignore
        guard let api = capturedAPI else { return }
        if api.sameSettingsScope(as: model.api) {
            await model.askPersona(prompt)
        } else {
            do {
                let session = try await api.startConversation(prompt: prompt)
                model.openAssistantConversation(session.key)
            } catch { model.show(error) }
        }
    }

    private func showDetail(_ response: KBDetailResponse) {
        let name = Self.shown(entry, detail: response).name
        removedLinks = KBRemovedLink.rows(in: response.detail, name: name)
        chatInbox = KBChatInbox.Page(response)
        if response.detail.kind == KBKind.recordings.rawValue {
            let sentences = response.detail.recordingSentences
            recordingSentences = sentences
            recordingSummary = response.detail.minutes.map { RecordingMinutesCards.summary($0, sentences: sentences) }
        } else {
            recordingSentences = []
            recordingSummary = nil
        }
        detail = response
        error = nil
        #if os(iOS)
        startWatchingAttendance(response.detail)
        #endif
    }

    private var recordingUUID: UUID? {
        guard entry.kind == KBKind.recordings.rawValue else { return nil }
        return UUID(uuidString: entry.id)
    }

    /// Full-credential hub API for recording artifact and photo routes on this recording detail (omits
    /// `X-Persona-Manager` while preserving the recording detail's exact hub config and credentials).
    private var recordingMediaAPI: APIClient? {
        capturedAPI?.manager(nil)
    }

    private func showsStructuredRecordingMinutes(_ detail: KBDetail) -> Bool {
        #if os(iOS)
        return detail.kind == KBKind.recordings.rawValue && recordingUUID != nil && recordingSummary != nil
        #else
        return false
        #endif
    }

    #if os(iOS)
    private func startWatchingRecording() {
        guard let recID = recordingUUID else { return }
        let mediaAPI = recordingMediaAPI
        if watchedRecording != recID {
            stopWatchingRecording()
            watchedRecording = recID
        }
        MeetingArtifacts.shared.watch(recID, by: artifactWatchOwner, api: mediaAPI)
        Task { _ = await MeetingPhotos.shared.refresh(recID, api: mediaAPI) }
    }

    private func stopWatchingRecording() {
        if let recID = watchedAttendance {
            watchedAttendance = nil
            HubMeetingAttendance.shared.unwatch(recID, by: artifactWatchOwner)
        }
        guard let recID = watchedRecording else { return }
        watchedRecording = nil
        MeetingArtifacts.shared.unwatch(recID, by: artifactWatchOwner)
    }

    /// A meeting's Persona role is followed once its detail says it is one (Persona attends it, or it is a meeting),
    /// unless the hub's recording module is off (#15214), which takes `GET …/live` with it.
    private func startWatchingAttendance(_ detail: KBDetail) {
        guard let recID = recordingUUID, watchedAttendance != recID, let meta = detail.recordingMeta,
              meta.isMeeting || meta.attendance != nil, detail.paused?.isModuleOff != true else { return }
        watchedAttendance = recID
        HubMeetingAttendance.shared.watch(recID, by: artifactWatchOwner, api: recordingMediaAPI)
    }

    private func openArtifactURL(_ url: URL) {
        if let target = ArtifactSafariTarget(url: url) { safariTarget = target }
    }

    private func jumpToArtifact(_ n: Int, proxy: ScrollViewProxy) {
        withAnimation(reduceMotion ? nil : Theme.Motion.layout) {
            proxy.scrollTo(RecordingArtifactAnchor.id(n), anchor: .center)
        }
        litArtifact = n
        Task {
            try? await Task.sleep(for: .seconds(2))
            if litArtifact == n { withAnimation(Theme.Motion.standard) { litArtifact = nil } }
        }
    }

    private func jumpToSentence(_ seconds: Double, proxy: ScrollViewProxy) {
        guard let index = RecordingMinutes.sentenceIndex(at: seconds, in: recordingSentences) else { return }
        let ids = RecordingDetailView.stableIDs(recordingSentences)
        withAnimation(reduceMotion ? nil : Theme.Motion.layout) {
            proxy.scrollTo(ids[index], anchor: .center)
        }
        litSentence = index
        Task {
            try? await Task.sleep(for: .seconds(2))
            if litSentence == index { withAnimation(Theme.Motion.standard) { litSentence = nil } }
        }
    }
    #endif

    /// Whether this phone opens Inbox items: not while the hub's navigation hides the Inbox page, where a link to one
    /// goes back to the start (`returnToStartIfHidden`).
    private var opensInbox: Bool {
        #if os(iOS)
        !model.hiddenNavigationPages.contains(.inbox)
        #else
        true
        #endif
    }

    /// An Inbox item of this chat, opened in the Inbox as a link to it opens; a sheet this page is in closes first.
    private func openInboxItem(_ item: KBInboxItem) {
        Haptics.tap()
        if shownAsSheet { dismiss() }
        model.openKBInboxItem(item.id, manager: capturedAPI?.managerID)
    }

    private func load() async {
        if capturedAPI == nil { capturedAPI = inheritedAPI ?? model.api?.currentAssistantSettings() }
        #if DEBUG && os(iOS)
        if let sample = RecordingSamples.readOnlyDetailIfAsked(entry: entry) {
            showDetail(sample)
            return
        }
        #endif
        guard let api = capturedAPI, changingLink == nil else { return }
        #if os(iOS)
        startWatchingRecording()
        #endif
        let revision = relationshipRevision
        do {
            let response = try await api.kbDetail(entry.kind, id: entry.id, query: query)
            guard revision == relationshipRevision else { return }
            showDetail(response)
            #if DEBUG
            // `-showKnowledgeFacts YES` / `-showKnowledgeUnlink YES` with `-showKnowledgeEntry <kind>/<id>`: the confirmed
            // facts editor, or the question for the first link that can be removed, up once the entry loads (screenshots).
            if !debugOpened, let d = detail?.detail {
                debugOpened = true
                if UserDefaults.standard.bool(forKey: "showKnowledgeFacts") { factsEditor = true }
                // `-showKnowledgePoint YES` on a topic: its first point's sheet.
                if UserDefaults.standard.bool(forKey: "showKnowledgePoint"), let p = KBTopics.group(d.points).points.first ?? d.points?.first {
                    openPoint = KBOpenPoint(point: p, links: d.links ?? [], crumbs: [Self.shown(entry, detail: detail).name] + (p.path ?? []))
                }
                if UserDefaults.standard.bool(forKey: "showKnowledgeUnlink") {
                    unlinking = d.links?.lazy.compactMap { KBRelationship.removal(d, name: Self.shown(entry, detail: detail).name, linked: $0) }.first
                }
            }
            #endif
        } catch {
            // Cancelled (the page went away mid-load) is not an error to show.
            if revision == relationshipRevision, let shown = error.shown { self.error = shown }
        }
    }
}

/// A Moments post in a project: author, day and comments on a line, how it bears on the project, then the text.
struct KBMomentRow: View {
    var moment: KBMomentRef

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.sm) {
                Text(moment.author).font(Theme.Font.labelStrong).lineLimit(1)
                if let at = moment.at { Text(WhenText.text(of: at)).font(Theme.Font.label).foregroundStyle(.tertiary).lineLimit(1) }
                Spacer(minLength: 0)
                if moment.comments > 0 {
                    HStack(spacing: Theme.Space.xxs) {
                        ThemedIcon(Theme.Icon.conversation)
                        Text("\(moment.comments)").monospacedDigit()
                    }
                    .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1).fixedSize()
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel("\(moment.comments) comments")
                }
            }
            if let note = moment.note, !note.isEmpty {
                Text(note).font(Theme.Font.secondaryMedium).foregroundStyle(Theme.accent).lineLimit(1)
            }
            Text(moment.text).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(2)
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityElement(children: .combine)
    }
}

/// One archived Moments post: its text and every comment as the crawler kept them, long ones in chunks.
struct KBMomentView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.knowledgeSettingsAPI) private var inheritedAPI
    @State private var capturedAPI: APIClient?
    var ref: KBMomentRef
    @State private var chunks: [String]?
    @State private var error: String?
    /// The archive's name for the feed, once loaded (the project's row may not have said).
    @State private var feed: String?

    var body: some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: Theme.Space.m) {
                if let note = ref.note, !note.isEmpty {
                    Label(note, systemImage: Theme.Icon.link).font(Theme.Font.secondaryMedium).foregroundStyle(Theme.accent)
                }
                if let chunks {
                    ForEach(Array(chunks.enumerated()), id: \.offset) { _, c in
                        Markdown(c).markdownTheme(.persona).readingContent().textLookupSurface("knowledge")
                    }
                } else if let error {
                    Label(error, systemImage: Theme.Icon.error).foregroundStyle(Theme.danger).font(Theme.Font.caption)
                } else {
                    ProgressView().frame(maxWidth: .infinity).padding(.vertical, Theme.Space.xl)
                }
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
        }
        .themedPage()
        .detailTitle(KBMoments.feedName(feed ?? ref.feed))
        .navigationBarTitleDisplayMode(.inline)
        .task { await load() }
    }

    private func load() async {
        if capturedAPI == nil { capturedAPI = inheritedAPI ?? model.api?.currentAssistantSettings() }
        guard let api = capturedAPI else { return }
        do {
            let post = try await api.kbMoment(ref.id)
            if let f = post.post?.feed, !f.isEmpty { feed = f }
            chunks = MarkdownChunks.split(SingleTildeEscape.apply(Links.markdown(KBMomentView.dropTitle(post.markdown))), lines: 40)
            error = nil
        } catch {
            if let shown = error.shown { self.error = shown }
        }
    }

    /// The archive's "# <feed> · title" line: the page title says it.
    static func dropTitle(_ md: String) -> String {
        KnowledgeDetailView.dropTitle(md).trimmingCharacters(in: .whitespacesAndNewlines)
    }
}

/// What a doc, meeting or event says about itself besides its tagging: when, and its link.
struct ItemFacts {
    var at: Date?
    var url: URL?
    var whenLabel: String
    var openLabel: String
    var isEmpty: Bool { at == nil && url == nil }

    init?(kind: String, meta: JSONValue?) {
        guard let k = KBKind(rawValue: kind), [.docs, .meetings, .events].contains(k), let meta else { return nil }
        at = meta["at"]?.string.flatMap(Self.parse)
        url = meta["url"]?.string.flatMap { $0.isEmpty ? nil : URL(string: $0) }
        whenLabel = k == .docs ? String(localized: "Mentioned") : k == .meetings ? String(localized: "Meeting Time") : String(localized: "Time")
        openLabel = k == .docs ? String(localized: "Open Document") : k == .meetings ? String(localized: "Open Meeting Notes") : String(localized: "Open Event")
    }

    /// "Fri, Oct 30, 14:00" (24-hour: SwiftUI's hour style is 12-hour in Chinese, docs/lessons/ios.md), the year when not this one.
    static func format(_ d: Date, now: Date = .now) -> String {
        let f = DateFormatter()
        f.locale = .current
        let sameYear = Calendar.current.component(.year, from: d) == Calendar.current.component(.year, from: now)
        // Templates with HH keep the 24-hour clock; zh-Hans renders 「M月d日 EEE HH:mm」 / 「y年M月d日 HH:mm」.
        f.setLocalizedDateFormatFromTemplate(sameYear ? "MMMdEEEHHmm" : "yMMMdHHmm")
        return f.string(from: d)
    }

    /// RFC 3339 with or without fractions (Go writes nanoseconds); Go's zero time counts as none.
    static func parse(_ s: String) -> Date? {
        JSON.parseDate(s).flatMap { $0.timeIntervalSince1970 > 0 ? $0 : nil }
    }
}

/// A place a search found in an entry: where (Profile, Chat History · day), the line with the matches highlighted, and for a message
/// the one before and after it in grey.
struct KBMatchRow: View {
    var match: KBMatch
    var query: String

    var body: some View {
        let hit = match.hit
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(hit.day.map { String(localized: "Chat History · \(KBDayView.title($0))") } ?? hit.source)
                .font(Theme.Font.label).foregroundStyle(.tertiary).lineLimit(1)
            if match.day != nil {
                if let b = match.before?.last { context(b) }
                KBMessageText(line: KBMessageLine(match.line), query: query, lineLimit: 4)
                if let a = match.after?.first { context(a) }
            } else {
                Text(KBHitRow.marked(hit.text, query)).font(Theme.Font.secondary).lineLimit(4)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
    }

    private func context(_ raw: String) -> some View {
        let l = KBMessageLine(raw)
        return Text(l.sender.isEmpty ? l.text : String(localized: "\(l.sender): \(l.text)"))
            .font(Theme.Font.label).foregroundStyle(.tertiary).lineLimit(1)
    }
}

/// One archived message: who and when on a line, then what was said, with the searched words highlighted.
struct KBMessageText: View {
    var line: KBMessageLine
    var query: String
    var lineLimit: Int? = nil

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            if !line.sender.isEmpty || !line.time.isEmpty {
                HStack(spacing: Theme.Space.sm) {
                    Text(line.sender).font(Theme.Font.labelStrong).lineLimit(1)
                    Text(line.time).font(Theme.Font.label.monospacedDigit()).foregroundStyle(.tertiary).lineLimit(1)
                }
            }
            Text(KBHitRow.marked(line.text, query)).font(Theme.Font.secondary).lineLimit(lineLimit)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// One day of a chat's archive, opened at a found message (marked, and scrolled to), with the days around it.
struct KBDayView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.knowledgeSettingsAPI) private var inheritedAPI
    @State private var capturedAPI: APIClient?
    var chat: String
    var chatName: String
    @State var day: String
    /// The found message's line in the day file (it may be a continuation line of a longer message).
    var focus: Int?
    var query: String
    @State private var page: KBDay?
    @State private var error: String?

    var body: some View {
        ScrollViewReader { proxy in
            List {
                if let page {
                    Section {
                        ForEach(page.messages) { m in
                            let on = m.n == target(page)
                            KBMessageText(line: KBMessageLine(m.text), query: query)
                                .padding(.vertical, Theme.Space.xxs)
                                .listRowBackground(on ? Theme.accent.opacity(0.12) : nil)
                                .id(m.n)
                                .accessibilityIdentifier(on ? "kb.focus" : "")
                        }
                    } header: {
                        Text("\(page.messages.count) messages")
                    }
                    Section {
                        HStack {
                            if let prev = page.prev, !prev.isEmpty {
                                Button { go(prev) } label: { Label(Self.title(prev), systemImage: Theme.Icon.back).lineLimit(1) }
                            }
                            Spacer()
                            if let next = page.next, !next.isEmpty {
                                Button { go(next) } label: {
                                    Label(Self.title(next), systemImage: Theme.Icon.disclosure).labelStyle(TrailingIcon()).lineLimit(1)
                                }
                            }
                        }
                        .buttonStyle(.borderless)
                        .font(Theme.Font.secondaryMedium)
                    }
                } else if let error {
                    Section { Label(error, systemImage: Theme.Icon.error).foregroundStyle(Theme.danger).font(Theme.Font.caption) }
                } else {
                    Section { ProgressView().frame(maxWidth: .infinity).padding(.vertical, Theme.Space.xl) }.listRowBackground(Color.clear)
                }
            }
            .listStyle(.insetGrouped)
            .themedPage()
            .navigationBarTitleDisplayMode(.inline)
            .navigationTitle(Self.title(day))
            .pageToolbar {
                ToolbarItem(placement: .principal) {
                    VStack(spacing: 0) {
                        Text(Self.title(day)).font(Theme.Font.heading).lineLimit(1)
                        Text(chatName).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                    }
                }
            }
            .task(id: day) {
                await load()
                // Laid out first, then to the found message (a few rows above it stay in sight).
                guard let page, let t = target(page), page.day == day else { return }
                try? await Task.sleep(for: .milliseconds(80))
                proxy.scrollTo(t, anchor: .center)
            }
        }
    }

    /// The message the focus line is in: the last one starting at or before it.
    private func target(_ page: KBDay) -> Int? {
        guard let focus, page.day == day else { return nil }
        return page.messages.last(where: { $0.n <= focus })?.n
    }

    private func go(_ d: String) {
        Haptics.tap()
        day = d
    }

    private func load() async {
        if capturedAPI == nil { capturedAPI = inheritedAPI ?? model.api?.currentAssistantSettings() }
        guard let api = capturedAPI else { return }
        do {
            page = try await api.kbDay(chat: chat, day: day)
            error = nil
        } catch {
            if let shown = error.shown { self.error = shown }
        }
    }

    /// "2026-10-30" → "Fri, Oct 30" (with the year when it is not this one).
    static func title(_ day: String) -> String {
        guard let d = dayFormat.date(from: day) else { return day }
        let sameYear = Calendar.current.component(.year, from: d) == Calendar.current.component(.year, from: .now)
        return (sameYear ? shortFormat : longFormat).string(from: d)
    }
    private static let dayFormat: DateFormatter = {
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "yyyy-MM-dd"
        return f
    }()
    private static let shortFormat: DateFormatter = {
        let f = DateFormatter()
        f.locale = .current
        f.setLocalizedDateFormatFromTemplate("MMMdEEE") // zh-Hans: 「M月d日 EEE」
        return f
    }()
    private static let longFormat: DateFormatter = {
        let f = DateFormatter()
        f.locale = .current
        f.setLocalizedDateFormatFromTemplate("yMMMdEEE") // zh-Hans: 「y年M月d日 EEE」
        return f
    }()
}

/// Title, then icon (a "next day ›" button).
private struct TrailingIcon: LabelStyle {
    func makeBody(configuration: Configuration) -> some View {
        HStack(spacing: Theme.Space.xs) { configuration.title; configuration.icon }
    }
}

/// One timeline line: a dot on a rail, when and from where in small type, then what happened.
struct KBTimelineRow: View {
    var line: KBLogLine
    var first: Bool
    var last: Bool
    static let rail = Color.primary.opacity(0.1)

    var body: some View {
        HStack(alignment: .top, spacing: Theme.Space.m) {
            ZStack(alignment: .top) {
                // The rail joins the dots: none above the newest, none below the oldest shown.
                VStack(spacing: 0) {
                    Rectangle().fill(first ? Color.clear : Self.rail).scaledFrame(width: Theme.Size.rule, height: Theme.Size.markS)
                    Rectangle().fill(last ? Color.clear : Self.rail).frame(width: Theme.Size.rule).frame(maxHeight: .infinity)
                }
                Circle().fill(first ? Theme.accent : Color.secondary.opacity(0.45))
                    .scaledFrame(width: Theme.Size.dotL, height: Theme.Size.dotL)
                    .padding(.top, Theme.Space.m)
            }
            .scaledFrame(width: Theme.Size.markXS)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.sm) {
                    if !line.when.isEmpty { Text(line.shortWhen()).font(Theme.Font.labelStrong.monospacedDigit()) }
                    if !line.source.isEmpty { Text(line.source).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1) }
                }
                .foregroundStyle(first ? Theme.accent : .secondary)
                Text(line.text).font(Theme.Font.secondary).fixedSize(horizontal: false, vertical: true)
            }
            .padding(.vertical, Theme.Space.s)
            Spacer(minLength: 0)
        }
        .accessibilityElement(children: .combine)
    }
}

/// A related entry: its tile, name and one line.
struct KBLinkRow: View {
    var entry: KBEntry

    var body: some View {
        HStack(spacing: Theme.Space.m) {
            KBAvatar(entry: entry, size: 30)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(entry.name).font(Theme.Font.secondaryMedium).lineLimit(1)
                if let l = entry.oneLine, !l.isEmpty { Text(l).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1) }
            }
        }
    }
}
/// Importance, relevance, tags (and a project's kind / status) set by hand; the hub keeps them over the automatic ones.
struct KBTagEditor: View {
    @Environment(AppModel.self) private var model
    @Environment(\.knowledgeSettingsAPI) private var inheritedAPI
    @State private var capturedAPI: APIClient?
    @Environment(\.dismiss) private var dismiss
    var entry: KBEntry
    var saved: () async -> Void
    @State private var importance = ""
    @State private var relevance = 50.0
    @State private var tags = ""
    @State private var projectKind = "short"
    @State private var status = "active"
    @State private var saving = false
    @State private var error: String?

    var body: some View {
        NavigationStack {
            Form {
                Section("Importance") {
                    Picker("Importance", selection: $importance) {
                        ForEach(["P0", "P1", "P2", "P3"], id: \.self) { Text($0).tag($0) }
                    }
                    .pickerStyle(.segmented)
                }
                Section {
                    Slider(value: $relevance, in: 0...100, step: 5)
                } header: { Text("Relevance to Me \(Int(relevance))") }
                Section {
                    TextField(String(localized: "Separate with spaces"), text: $tags)
                } header: { Text("Tags") }
                if entry.kind == KBKind.projects.rawValue {
                    Section("Project") {
                        Picker("Type", selection: $projectKind) {
                            Text("Short-Term (Request)").tag("short")
                            Text("Long-Term (Mission)").tag("long")
                        }
                        Picker("Status", selection: $status) {
                            Text("Active").tag("active")
                            Text("Pause").tag("paused")
                            Text("Done [Task Sheets f28461]").tag("done")
                            Text("Not a Project").tag("ignored")
                        }
                    }
                }
                if let error {
                    Section { Label(error, systemImage: Theme.Icon.error).foregroundStyle(Theme.danger).font(Theme.Font.caption) }
                }
            }
            .navigationTitle(entry.name)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { dismiss() }
                SheetConfirm(id: "kb-entry-save", name: String(localized: "Save"), busy: saving) { Task { await save() } }
            }
            .onAppear {
                if capturedAPI == nil { capturedAPI = inheritedAPI ?? model.api?.currentAssistantSettings() }
                importance = entry.importance?.isEmpty == false ? entry.importance! : "P2"
                relevance = Double(entry.relevance)
                tags = (entry.tags ?? []).joined(separator: " ")
                if let extra = entry.extra, entry.kind == KBKind.projects.rawValue {
                    let parts = extra.components(separatedBy: " · ")
                    projectKind = parts.first ?? "short"
                    status = parts.count > 1 ? parts[1] : "active"
                }
            }
        }
        .presentationDetents([.medium, .large])
    }

    private func save() async {
        guard let api = capturedAPI else { return }
        saving = true
        defer { saving = false }
        let isProject = entry.kind == KBKind.projects.rawValue
        let u = KBUpdate(importance: importance, relevance: Int(relevance),
                         tags: tags.split(whereSeparator: \.isWhitespace).map(String.init),
                         status: isProject ? status : nil, projectKind: isProject ? projectKind : nil)
        do {
            try await api.kbUpdate(entry.kind, id: entry.id, u)
            Haptics.success()
            await saved()
            dismiss()
        } catch {
            self.error = error.shown
            Haptics.error()
        }
    }
}

/// An Agent handed to Persona: who it is and where it runs, so Persona can read it, follow up, and file its result
/// under the right project (the knowledge base's project dirs).
enum AgentHandoff {
    static func prompt(_ s: Session, machine: String?) -> String {
        let title = s.title.isEmpty ? (s.cwd as NSString).lastPathComponent : s.title
        var text = "机器：\(machine ?? s.machineID)（\(s.machineID)）\n会话：\(s.sessionID)\n目录：\(s.cwd)\n状态：\(s.state.rawValue)" // i18n-ignore
        if let last = s.lastText, !last.isEmpty { text += "\n最后说的：\(String(last.prefix(800)))" } // i18n-ignore
        let ref = ContextRef(kind: "context", title: "Agent · \(title)", url: "", text: text)
        return ref.xml + "\n\n看一下这个 Agent（agent_read）：它在做什么、做到哪了、有没有在等我。它属于哪个项目就把进展记进项目（kb_update，没登记目录的顺便登记 dirs）；" // i18n-ignore
            + "需要我拍板的列出来，能替我推进的直接推进。" // i18n-ignore
    }
}
