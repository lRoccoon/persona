import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Modal, sheet, full-screen cover, and confirmation-dialog coordinator for `ChatView`.
/// Keeps presentation chains isolated from `ChatView.body` in `@inline(never)` segments (`MainPagesStackTests`).
extension ChatView {
    @inline(never) func applyChatPresentation(_ base: AnyView) -> AnyView {
        #if os(iOS)
        let presented = style == .assistant && !backgroundActivity
            ? AnyView(base.modifier(DirectionClearPresentation(key: key, manager: feedManager, model: model))) : base
        #else
        let presented = base
        #endif
        return presented
        // Unified Session Overview sheet (iPhone .medium/.large) / inspector (iPad) + full Subagent Detail navigation (#27, #14322).
        .modifier(SessionOverviewPresentation(
            parent: key,
            assistant: style == .assistant,
            on: !backgroundActivity,
            ui: overviewUI
        ))
        .stackSegment()
        .sheet(isPresented: Binding(get: { style == .assistant && TasksStore.shared.showBoard },
                                    set: { TasksStore.shared.showBoard = $0 }),
               onDismiss: {
                   let tasks = TasksStore.shared
                   if let id = tasks.openAfterBoard { tasks.openAfterBoard = nil; tasks.detailTask = id }
                   if let key = tasks.openAgentAfterBoard { tasks.openAgentAfterBoard = nil; tasks.detailAgent = key }
               }) {
            TaskBoardSheet(conversation: key.sessionID, key: key, itemManager: itemManager)
        }
        // A task's own detail: assigning detailTask must not be a dead link. iPhone dispatch links push a live Agent
        // directly; this is the starting/no-Agent fallback and the normal task detail.
        // Not where the stack takes it by value (the Sidebar layout's page, `taskDetailByValue`, #13156).
        .detailPresentation(isPresented: Binding(get: { style == .assistant && !taskDetailByValue
                                                        && (TasksStore.shared.detailTask != nil || TasksStore.shared.detailAgent != nil) },
                                                 set: { if !$0 { TasksStore.shared.detailTask = nil; TasksStore.shared.detailAgent = nil } })) {
            Group {
                if let id = TasksStore.shared.detailTask {
                    TaskDetailSheet(todoID: id, initialAgent: TasksStore.shared.detailTaskAgent).id(id)
                }
                else if let key = TasksStore.shared.detailAgent { TaskDetailSheet(agent: key) }
            }
        }
        .stackSegment()
    }


    @inline(never) func applyChatSessionModals(_ base: AnyView) -> AnyView {
        // One stack: the chat takes the whole screen. Beside the list (split) the tab bar stays, or there is no way out.
        base
        .hidesTabBarWhenShown(style == .dev && split == nil)
        .fullScreenCover(isPresented: Binding(get: { showTerminal && session?.canTerminal == true },
                                              set: { showTerminal = $0; if !$0 { resumeOnOpen = false } })) {
            TerminalCover(key: key, switchTo: switchTo, resumeOnOpen: resumeOnOpen).presentationBackground(.clear)
        }
        .cardTerminalHost(cardTerminal)
        .stackSegment()
        .renameSessionAlert($renaming)
        // The presenters that each hold a binding to a session (rename, link to a todo, close, delete) got one more
        // with the link sheet: cut in two (#9709, `MainPagesStackTests`).
        .stackSegment()
        #if os(iOS)
        .sheet(item: Binding(get: { AgentMenuRouting.shared.linkingSession },
                              set: { AgentMenuRouting.shared.linkingSession = $0 })) {
            TodoLinkAgentSheet(session: $0)
        }
        #endif
        .confirmClose($closing) { closedAgent($0, order: []) }
        .confirmDeleteSession($deleting)
        .confirmPermanentDelete(deletingAssistant)
        .stackSegment()
        // Deleted here or from the list beside it: the chat goes (AppModel.deletedSession).
        .onChange(of: model.deletedSession) { _, gone in if let gone { closedAgent(gone, order: []) } }
        .stackSegment()
        .sheet(item: $file) { ref in
            FileViewer(ref: ref, key: key)
                .environment(\.showInFiles, (session?.cwd ?? "").isEmpty ? nil : { target in
                    file = nil
                    filesReveal = target
                    withAnimation(Theme.Motion.standard) { pane = .files }
                })
        }
        .stackSegment()
        // Presented here, pushed in Knowledge: the ✕ belongs to the sheet (#9653).
        .sheet(item: $openedKnowledge) { entry in
            NavigationStack { KnowledgeDetailView(entry: entry).toolbar { SheetClose { openedKnowledge = nil } } }
        }
        .sheet(isPresented: $planOpen, onDismiss: { historicalPlan = nil }) { PlanSheet(plan: historicalPlan ?? latestPlan) }
        .stackSegment()
    }


    @inline(never) func applyChatDetailModals(_ base: AnyView) -> AnyView {
        base
        #if DEBUG
        // Simulator automation: `-showComposerPhoto YES` puts a made-up picture in the composer, as if picked from
        // Photos (the UI tests of a sent picture showing in the chat); `-showComposerPhoto 22` that many, past the hub's
        // pictures too (#12973's screenshots: the rest go as files).
        .task {
            let d = UserDefaults.standard
            let count = max(d.bool(forKey: "showComposerPhoto") ? 1 : 0, d.integer(forKey: "showComposerPhoto"))
            if count > 0 { model.composerInbox[key, default: []].append(contentsOf: Array(repeating: Self.debugPhoto, count: count)) }
        }
        // Simulator automation: `-openFirstImage YES` opens the viewer on the first image once it loads.
        .onChange(of: store.rows.count) { _, _ in
            guard UserDefaults.standard.bool(forKey: "openFirstImage"), debugImages == nil else { return }
            let imgs = store.items.compactMap(\.image)
            if !imgs.isEmpty { debugImages = imgs }
        }
        .fullScreenCover(isPresented: Binding(get: { debugImages != nil }, set: { if !$0 { debugImages = [] } })) {
            if let imgs = debugImages, !imgs.isEmpty {
                ImageViewer(images: imgs, index: imgs.count - 1, conversation: imgs) { img in
                    model.composerInbox[key, default: []].append(img)
                }
            }
        }
        #endif
        // Pushed into the detail column in regular width (iPad, #2816), a sheet otherwise.
        .stackSegment()
        .hubLinkSheet($hubSheet)
        .detailPresentation(isPresented: $showTodoDetail) {
            if let s = session, let todoID = s.todo?.id,
                TodosLogic.isOnTodosHub(sessionGroup: s.key.group, hubGroup: model.hub?.group) {
                DetailStack {
                    TodoDetailView(todoID: todoID).sheetDone { showTodoDetail = false }
                }
            }
        }
        .stackSegment()
    }


    @inline(never) func applyChatSheetModals(_ base: AnyView) -> AnyView {
        base
        .sheet(item: $link) { t in LinkSheet(target: t, key: key, choosePreview: { openPort($0.link, name: $0.name) }) }
        .readinessSheets($readinessRoute)
        .onChange(of: showAssistantModel) { _, on in
            if on, assistantPanel?.key != key {
                assistantPanel = model.assistantModelPanel(
                    key: key,
                    machine: session?.executionMachineRef ?? key.machineRef,
                    defaultRule: conversationDefaultRule
                )
            }
        }
        .sheet(isPresented: $showAssistantModel, onDismiss: {
            assistantPanel?.cancelSwitch()
            assistantPanel = nil
            exhaustedAccount = nil
        }) {
            if let assistantPanel, assistantPanel.key == key, session?.unlisted != true {
                AssistantModelSheet(session: model.session(key), panel: assistantPanel, exhaustedAccount: exhaustedAccount)
            }
        }
        #if os(iOS)
        .sheet(isPresented: $previewing, onDismiss: {
            if let o = previewPicked { previewPicked = nil; openPort(o.link, name: o.name) }
        }) {
            if let cwd = session?.cwd { PreviewChooser(key: key, cwd: cwd) { o in previewPicked = o; previewing = false } }
        }
        #endif
        .sheet(isPresented: $sharingAgentSession) {
            if let s = session, !s.assistant, !s.unlisted {
                AgentSharingSheet(session: s)
                    .presentationDetents([.large])
            }
        }
        #if os(iOS)
        .sheet(item: $directionLink) { linkedDirectionMessage($0) }
        #endif
        .stackSegment()
    }


    @inline(never) func applyChatMessageSheets(_ base: AnyView) -> AnyView {
        base
        .sheet(item: $menu.sharing) { m in MessageShareSheet(message: m) }
        #if os(iOS)
        .sheet(isPresented: Binding(get: { menu.turnUsage != nil }, set: { if !$0 { menu.turnUsage = nil } })) {
            if let usage = menu.turnUsage { ReplyUsageDetails(detail: usage.detail, lines: usage.lines) }
        }
        .sheet(item: $menu.forwarding, onDismiss: forwardDone) { d in ForwardSheet(draft: d) { forwardPicked = $0 } }
        .sheet(item: $exporting) { r in ChatExportSheet(request: r, pick: pick).presentationDetents([.large]) }
        .sheet(item: $forwardNewAgent) { f in
            NewChatView(contextBlock: f.refs.map(\.xml).joined(separator: "\n"), forwarded: f.refs, forwardedImages: f.images,
                        onlyGroup: key.group) { s in
                forwardNewAgent = nil
                model.open(s.key)
            }
        }
        #endif
        .rewindDialogs(menu: menu)
        .sheet(item: $menu.rewindPoint) { start in RewindPointSheet(key: start.key, start: start.id, menu: menu) }
        .stackSegment()
    }

    /// A permission mode picked in the header or the composer's model menu: asks first where `SessionModes.confirmation`
    /// says so (into Allow Everything; out of it when the agent cannot come back), else switches at once.
    func requestMode(_ mode: String) {
        // Against the mode it runs in as the menus tick it: a session that lists its own modes (#8261) is in its own
        // approval when it reports none. While a restart into Allow Everything waits (`bypassPending`), picking the
        // checked mode again sends it to the node so the restart is called off without switching modes (#7996 review).
        guard SessionModes.appliesPick(session, to: mode), !modeChanging else { return }
        if let kind = SessionModes.confirmation(session, to: mode) {
            modeConfirm = ModeConfirm(mode: mode, kind: kind)
        } else {
            applyMode(mode)
        }
    }

    func applyMode(_ mode: String) {
        modeChanging = true
        Task {
            _ = await model.setModes(key, permissionMode: mode) // a refusal is shown by the model, the mode stays as it was
            modeChanging = false
        }
    }

    func modeConfirmTitle(_ c: ModeConfirm) -> String {
        switch c.kind {
        case .allowEverything: String(localized: "Allow Everything?")
        case .leaveAllowEverything: String(localized: "Leave Allow Everything?")
        }
    }

    func modeConfirmAction(_ c: ModeConfirm) -> String {
        switch c.kind {
        case .allowEverything: String(localized: "Allow Everything")
        case .leaveAllowEverything: String(localized: "Switch to \(SessionModes.modeLabel(c.mode) ?? c.mode)")
        }
    }

    func modeConfirmMessage(_ c: ModeConfirm) -> String {
        switch c.kind {
        // A restart into it (#6513) says so, as its row does.
        case .allowEverything: [String(localized: "Edits files and runs commands without asking"), session.flatMap(SessionModes.bypassNote)].compactMap { $0 }.joined(separator: "\n")
        case .leaveAllowEverything: String(localized: "This agent wasn't started with Allow Everything, so it can't be switched back to it from here.")
        }
    }

}
