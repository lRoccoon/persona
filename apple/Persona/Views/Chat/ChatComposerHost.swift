import BeautifulUI
import PersonaKit
import PersonaModuleAPI
import PersonaWire
import PhotosUI
import SwiftUI
#if os(iOS)
import UIKit
#endif

private struct RouteAttachmentPrompt: Equatable {
    var conversation: String
    var todoID: String
    var title: String
    var raw: String
}

/// Which composer the chat draws where it is not the shell's choice (`usesShellComposer`).
enum ChatComposerKind {
    /// iPad and an open iPhone Duo keep their regular-width tabs and split, with the iPhone's
    /// expanding composer card in every style. Its width follows the page's readable width.
    static var padCard: Bool {
        #if os(iOS)
        true
        #else
        false
        #endif
    }

    /// The shell's composer where there is no shell: the iPad's.
    static var card: Bool { padCard }
}

struct Composer: View, Equatable {
    /// Where a refused send's card button goes (`ReadinessSheets`).
    @State private var failureRoute: ReadinessRoute?
    #if os(iOS)
    @State private var activePromptDraft: SessionKey?
    @Environment(\.phoneChatComposer) private var phoneComposer
    #endif
    /// What the page hands in; the rest it reads from the model itself. The page re-evaluates on every hub push for its
    /// conversation, and the composer (a text field, its buttons, the mode chips) used to go with it.
    nonisolated static func == (a: Self, b: Self) -> Bool {
        let baseEqual = a.key == b.key && a.status == b.status && a.placeholder == b.placeholder && (a.onCleared == nil) == (b.onCleared == nil)
            && (a.onOpenSession == nil) == (b.onOpenSession == nil)
            && a.covered == b.covered
            && a.assistantChrome == b.assistantChrome
            && a.itemManager == b.itemManager
            && (a.pickMode == nil) == (b.pickMode == nil)
            && (a.openAssistantModel == nil) == (b.openAssistantModel == nil)
        #if os(iOS)
        return baseEqual && (a.floatingController === b.floatingController)
        #else
        return baseEqual
        #endif
    }

    @Environment(AppModel.self) private var model
    #if os(iOS)
    @Environment(\.replySpeechContext) private var replySpeechContext
    #endif
    @Environment(\.shellChat) private var shellChat
    @Environment(\.shell) private var shell
    /// The shell's composer (`ShellComposerBar`): the assistant's conversation and, in the shell, an agent's too, in every
    /// style (#1091). Other platforms retain `ComposerRow` / `PromptComposer` and their mode chips. On the Mac
    /// the card in every style but BeautifulUI's (its prompt bar is already one): the field, and under it Add, the model
    /// and its modes, send / stop, as Codex's and ChatGPT's desktop apps (#2113).
    private var usesShellComposer: Bool { shellChat || shell != nil || ChatComposerKind.card }
    /// The current assistant's saved prompts for the "/" lists (#9436); observed through the store, which changes only when
    /// the list does, never while typing.
    #if os(iOS)
    private var composerPlacement: UIPlacementProjection? {
        model.link(key.group)?.composerShellPlacements.composer
    }
    #endif
    private var savedPrompts: SavedPromptStore { .shared }
    let key: SessionKey
    var status: SessionStatus
    private var assistantPlaceholder: String {
        if shell?.phoneChats == true, shellChat {
            return key == model.assistantMain
                ? String(localized: "Message \(model.assistantTitleName) [Phone Chats]")
                : String(localized: "Send a message [Phone Chats]")
        }
        return shellChat ? String(localized: "Ask \(model.assistantShownName)") : placeholder ?? String(localized: "Message Claude")
    }
    var placeholder: String?
    /// The link card covers the chat (ChatView's `link`): a picture handed in (a preview's screenshot, #150) lands without
    /// raising the keyboard, which would close the card.
    var covered = false
    /// Unified Assistant conversation chrome (#16165): fuses queued messages and task routing into `ShellComposerBar`'s
    /// top edge and arbitrates secondary advisory banners through `ComposerBannerCoordinator` while keeping all critical
    /// prompts visible.
    var assistantChrome = false
    /// The manager this conversation was opened for before its session is listed (`ChatView.itemManager`).
    var itemManager: String? = nil
    #if os(iOS)
    /// Coordinator for compact floating chrome expand triggers (`💬` focus, `+` attach, `🎙` dictation).
    var floatingController: CompactFloatingController? = nil
    #endif
    /// Glow While Replying (Settings › Appearance, off by default): the assistant's composer glows while its reply is
    /// being written (`working`), not while it waits on the user (`blocked`) and not in an Agent's chat.
    @StoredValue(ComposerGlowPrefs.enabledKey) private var glowEnabled = false
    private var glowsWhileReplying: Bool { glowEnabled && shellChat && status == .working }
    /// After /clear the pane runs a new session: the page follows it.
    var onCleared: ((SessionKey) -> Void)? = nil
    /// Auto-resume or another composer action sent into a different target session: the page follows it.
    var onOpenSession: ((SessionKey) -> Void)? = nil
    /// The box got or lost the keyboard.
    var onFocus: ((Bool) -> Void)? = nil
    /// A permission mode picked in the model menu goes through the page, which asks first where it must (#3719).
    var pickMode: ((String) -> Void)? = nil
    /// The page owns the conversation model sheet so both this row and a model-route card open the same picker.
    var openAssistantModel: (() -> Void)? = nil
    var pickAgyAccount: ((AgyAccountChoice) -> Void)? = nil
    private var draftState: ComposerDraftState { model.draftState(key) }
    private var text: String {
        get { draftState.text }
        nonmutating set { model.setDraft(newValue, for: key) }
    }
    /// Applies a typed draft edit while preserving hardware Return/Tab `@` menu selection (`MentionMenuKeys`).
    private func applyTypedDraft(_ new: String) {
        let current = draftState.text
        if mentionKeys.takesTypedPick(from: current, to: new, hardware: MentionMenuKeys.hardwareKeyboard,
                                      composing: TypedText.composingFocused, keyHeld: MentionMenuKeys.lineBreakKeyHeld) {
            MentionTypedPick.restoreField(current, over: new)
            return
        }
        model.setDraft(new, for: key)
    }
    /// The draft as the field edits it. A hardware Return or Tab that reached the draft instead of the field's key
    /// handler right after the open @ list's word picks its row, and the draft keeps what it was (`MentionMenuKeys`).
    private var textBinding: Binding<String> {
        let draft = draftState
        return Binding(get: { draft.text }, set: { applyTypedDraft($0) })
    }
    /// The failure notice Retry was tapped on: its note stays hidden (the host takes Continue, the list follows).
    @State private var retried: String?
    @State private var picks: [PhotosPickerItem] = []
    @State private var showPhotos = false
    @State private var showCamera = false
    @State private var moduleSheet: ModuleComposerAction? // a module's composer action whose sheet is up (Glasses Photo)
    @State private var showScan = false // Scan Document (#3720), only where the device can scan
    #if os(iOS)
    /// Add as Context › (#3721): the kind whose picker is open.
    @State private var contextPick: ContextPickKind?
    #endif
    /// The photos, videos and file uploads for the next message: the app keeps them per conversation, as it keeps the
    /// text (#2626), so a composer built again still has them.
    private var held: ComposerAttachments { model.composerAttachments(key) }
    private var images: [(UIImage, ImagePayload)] {
        get { held.images }
        nonmutating set { held.images = newValue }
    }
    private var videos: VideoAttachments { held.videos }
    private var files: FileAttachments { held.files }
    @State private var showFiles = false
    #if os(iOS)
    /// The iPhone's 「+」 panel (`AttachSheet`, Telegram's attachment menu).
    @State private var attachPanel = AttachPanel()
    @State private var mentionFilter: MentionSource.Filter?
    #endif
    /// The @ list's hardware keys, and the @word it was put away for (Escape, a swipe down; `MentionMenuKeys`).
    @State private var mentionKeys = MentionMenuKeys()
    @State private var selectionBox = ComposerSelectionBox()
    private var selection: TextSelection? {
        get { selectionBox.selection }
        nonmutating set { selectionBox.selection = newValue }
    }
    private var selectionBinding: Binding<TextSelection?> {
        let box = selectionBox
        return Binding(get: { box.selection }, set: { box.selection = $0 })
    }
    @State private var declarations = ExtensionTextContributions()
    @State private var confirmClear = false
    @State private var confirmMainClear = false
    @State private var routeAttachment: RouteAttachmentPrompt?
    @State private var clearing = false
    /// The draft a "/" row was picked into: the list stays closed for it until the draft changes.
    @State private var slashPicked: String?
    /// The chat's skills for the "/" list (#6171), read while it is up.
    @State private var skillPicks = SkillPicks()
    /// Escape dismissed the open "/" list while keeping focus in the box; resets when "/" leaves the draft or focus ends.
    @State private var slashDismissed = false
    /// `/permissions` (#6513): the mode list it opens, and the mode picked there, applied through `pickMode` once the
    /// sheet is gone (the page's confirmation is an alert, which can't show over it).
    @State private var showPermissions = false
    @State private var permissionsPick: String?
    @FocusState private var fieldFocused: Bool
    #if os(iOS)
    @State private var shellFocused = false
    private var focused: Bool {
        get { usesShellComposer ? shellFocused : fieldFocused }
        nonmutating set {
            if usesShellComposer { shellFocused = newValue } else { fieldFocused = newValue }
        }
    }
    #else
    private var focused: Bool {
        get { fieldFocused }
        nonmutating set { fieldFocused = newValue }
    }
    #endif
    /// The model menu's "Other Model…" (#1644): a model ID typed by hand, through POST …/modes.
    @State private var typingModel = false
    #if canImport(PersonaAgentSwitch)
    /// Running terminal Agent engine switch sheet (Claude Code ↔ Codex, #23393).
    @State private var showSwitchAgent = false
    #endif

    /// The composer's phone icon (docs/assistant/voice.md 6.1; #9887 one button: the one voice entry): only where a call
    /// can start. On the iPhone it calls this conversation through the system; elsewhere it is the voice chat in the app
    /// (the voice module's `ConversationVoice`). Why a call could not be placed shows over the app (`PersonaCalls.refusal`).
    private var voiceEntry: (() -> Void)? {
        guard model.voice?.offersCall(in: key) == true else { return nil }
        #if os(iOS)
        // A live call uses this same button to return to its screen.
        guard ComposerActionPlacement.voiceCall.shows(in: composerPlacement) || PersonaCalls.shared.isOwnerCallConversation(key) else { return nil }
        #endif
        return { startVoice() }
    }

    /// `inApp`: the voice chat in the app whatever the device (DEBUG `-openVoice`).
    private func startVoice(inApp: Bool = false) {
        focused = false
        model.voice?.start(key, inApp: inApp)
    }

    /// Voice Chat in the 「+」 menu of the composers with no phone icon (Apple Vision Pro's: the Mac has no call audio yet,
    /// docs/assistant/voice.md 6.9). The iPhone's and the iPad's + have none: the phone icon is their one voice entry.
    @ViewBuilder private var voiceMenuItem: some View {
        if model.voice?.listsVoiceChat == true {
            Button { startVoice() } label: { Label("Voice Chat", systemImage: Theme.Icon.voiceChannel) }
                .accessibilityIdentifier("composer-menu-voice")
        }
    }

    /// The active modules' composer actions (Glasses Photo) in the + menus that list their rows themselves, after Take
    /// Photo; each opens its sheet (`ComposerCaptureSheets`). `Modules.registry` is built once at launch: a plain read.
    @ViewBuilder private var moduleMenuItems: some View {
        ForEach(Modules.registry.composerActions) { action in
            Button { moduleSheet = action } label: { Label(String(localized: action.title), systemImage: action.symbol).lineLimit(1) }
        }
    }

    /// The terminal /clear command belongs to Claude Code panes.
    private var canClear: Bool {
        guard let s = model.session(key) else { return false }
        return SessionModes.paneClaude(s)
    }

    private var canAutoResumeStopped: Bool {
        #if os(iOS)
        guard let session = model.session(key), !session.canSend else { return false }
        return model.canAutoResumeStoppedAgent(session)
        #else
        return false
        #endif
    }

    private var isResumingStopped: Bool {
        #if os(iOS)
        return model.isResumingStoppedAgent(key)
        #else
        return false
        #endif
    }

    private var allowsSend: Bool {
        guard let session = model.session(key), offlineManager == nil,
              !session.isHealth || model.link(key.group)?.loadsHealth == true else { return false }
        if session.canSend {
            return model.offlineAgent(session)?.canHold != false
        }
        return canAutoResumeStopped
    }
    /// The manager whose conversation this is, while a hub with several has it offline: nothing goes to it until it is
    /// back; its history reads.
    private var offlineManager: HubManager? {
        if let s = model.session(key) { return model.offlineManager(of: s) }
        // Not listed yet: the manager the Persona page opened it for (an inbox item's).
        return model.assistantItemManagers[key].flatMap { model.managerRosters[key.group]?.offlineManager(of: $0) }
    }
    /// A health conversation's files go to the health space's reports/ (docs/assistant/health.md「Checkup reports」), not the temp directory.
    private var uploadDest: String? { model.session(key)?.isHealth == true ? Session.healthSpace : nil }

    /// /loop for Claude agents (`LoopCommand.offered`, as on the web): in the quick commands, with a line saying what
    /// a /loop draft will do.
    private var canLoop: Bool {
        guard let s = model.session(key), s.canSend else { return false }
        return LoopCommand.offered(agent: s.agent, sourceKind: s.sourceKind, assistant: s.assistant)
    }

    /// Puts the command word before what is in the box, which becomes its task, and the caret right after the word for
    /// an interval (/loop needs a task before it goes). A draft that already is the command stays as it is.
    private func startDraft(_ word: String) {
        let rest = text.trimmingCharacters(in: .whitespacesAndNewlines)
        if !LoopCommand.isDraft(rest) { text = word + rest }
        selection = TextSelection(insertionPoint: text.index(text.startIndex, offsetBy: min(word.count, text.count)))
        focused = true
    }

    private var canSend: Bool {
        if directionClear != nil, draftState.isMainClearDraft && ridingAlong == 0 { return true }
        return allowsSend && !isResumingStopped && !held.busy && (draftState.hasText || !images.isEmpty || !held.ready.isEmpty
            || !(model.composerContexts[key] ?? []).isEmpty || !(model.composerComments[key] ?? []).isEmpty)
    }

    /// Something rides along besides the text (photos, videos, files, quotes): the bar opens and sends without text.
    private var hasAttachments: Bool {
        !images.isEmpty || !videos.items.isEmpty || !files.items.isEmpty || !(model.composerContexts[key] ?? []).isEmpty || !(model.composerComments[key] ?? []).isEmpty
    }

    /// The launcher's list behind this session's model menus once read (#3754); nil: the fixed aliases.
    private var runningModels: [AgentModel]? { RunningModelLists.shared.models(key, model.session(key)) }

    /// An explicit model capability governs the picker (#6294). A node that takes picks offers its launcher's list once
    /// read. Stopped resumable Claude sessions persist model picks for next start (#28681). Without that capability, only
    /// live Claude Code panes get the terminal picker. The "/" list uses `takesModelCommand`.
    private var canPickModel: Bool {
        guard let s = model.session(key) else { return false }
        if !s.canSend {
            return model.canEditStoppedClaudeModel(s) && SessionModes.offersModels(s, list: runningModels)
        }
        if s.capabilities?.model != nil { return SessionModes.offersModels(s, list: runningModels) }
        return SessionModes.paneClaude(s)
    }

    /// The main Persona conversation is named by the hub's assistant snapshot; leaders and other Assistant chats
    /// carry the same assistant flag and can keep their own picks too (#9248).
    private var isMainAssistantChat: Bool { model.assistantMain == key }
    /// The hub keeps a conversation's own model pick (#5033); an older hub keeps nothing and the row stays read-only.
    private var assistantModelPickAvailable: Bool {
        model.session(key)?.unlisted != true && AssistantModelChoice.pickerAvailable(
            assistant: AssistantModelChoice.isAssistantSession(isMain: isMainAssistantChat,
                                                               sessionAssistant: model.session(key)?.assistant == true),
            keepsPick: model.keepsConversationModelPick(key.group))
    }
    @inline(never) private func assistantDefaultRuleFor(_ s: Session?) -> AssistantModelChoice.DefaultRule {
        AssistantModelChoice.defaultRule(isMain: isMainAssistantChat,
                                         supervisor: model.isBackgroundSupervisor(key.sessionID),
                                         leader: model.assistantLeaders.contains(key.sessionID),
                                         origin: s?.origin)
    }
    private var assistantDefaultRule: AssistantModelChoice.DefaultRule {
        assistantDefaultRuleFor(model.session(key))
    }
    /// What this conversation's next message runs on: its own pick, its inheritance rule, then the running process.
    @inline(never) private func resolveAssistantEffective() -> (AssistantModelChoice.Effective, APIClient.LaunchersResponse?)? {
        let s = model.session(key)
        guard AssistantModelChoice.isAssistantSession(isMain: isMainAssistantChat,
                                                      sessionAssistant: s?.assistant == true) else { return nil }
        // The response cache is unobserved; this small revision is the redraw signal after a fresh hub answer.
        _ = model.assistantLauncherRevision
        let rule = assistantDefaultRuleFor(s)
        let machine = s?.executionMachineRef ?? key.machineRef
        let response = model.cachedAssistantLaunchers(machine, main: rule.usesMainPurpose)
        let effective = AssistantModelChoice.effective(
            session: s,
            response: response,
            rule: rule,
            superviseResponse: rule == .supervise
                ? model.cachedAssistantLaunchers(machine, purpose: "assistant.supervise") : nil)
        return (effective, response)
    }
    private var assistantEffective: AssistantModelChoice.Effective? {
        resolveAssistantEffective()?.0
    }
    /// The model name the composer title and the modes menu row both show, from the one effective setup.
    @inline(never) private var assistantEffectiveName: String? {
        guard let (effective, response) = resolveAssistantEffective() else { return nil }
        return AssistantModelChoice.displayName(effective, response: response)
    }
    @inline(never) private func assistantModelTaskID() -> String {
        let s = model.session(key)
        let rule = assistantDefaultRuleFor(s)
        return "\(key.sessionID)-\(s?.assistant == true)-\(s?.effectiveMachineID ?? key.machineID)-\(rule)-\(model.assistantLauncherRequestRevision)"
    }
    @inline(never) private func refreshAssistantModels() async {
        guard assistantModelPickAvailable else { return }
        let s = model.session(key)
        let machine = s?.executionMachineRef ?? key.machineRef
        let rule = assistantDefaultRuleFor(s)
        _ = try? await model.assistantLaunchers(machine, refresh: true, main: rule.usesMainPurpose)
        if rule == .supervise {
            _ = try? await model.assistantLaunchers(machine, refresh: true, purpose: "assistant.supervise")
        }
    }

    @ViewBuilder private var extensionPrompts: some View {
        if !declarations.prompts.isEmpty {
            Section("Extension Prompts") {
                ForEach(declarations.prompts) { prompt in
                    Button {
                        text = ExtensionTextContributions.filling(prompt)
                        selection = TextSelection(insertionPoint: text.endIndex)
                        focused = true
                    } label: {
                        Label { Text(prompt.title).lineLimit(1) } icon: { ThemedIcon(Theme.Icon.insert) }
                    }
                    .accessibilityIdentifier("extension-prompt-\(prompt.id)")
                }
            }
        }
    }

    private var promptCommands: [PromptCommand] {
        // The main conversation adds `/clear` (#5100). The quick messages, /loop, /permissions, saved prompts (#9436) and extension prompts stay.
        var commands = PromptItems.commands(clear: canClear && !offersMainClear && !status.isActive && !clearing, loop: canLoop,
                                            permissions: canPickPermissions, includeMaintenance: composerOffersMaintenance)
            + PromptItems.saved(visibleSavedPrompts)
            + declarations.prompts.map {
            PromptCommand(String(localized: "/extension/\($0.title)", comment: "Menu name of a prompt an extension adds"), detail: $0.ownerName, insert: $0.text)
        }
        if directionClear != nil, !commands.contains(where: { $0.id == MainClearCommand.word }) {
            commands.append(PromptCommand(MainClearCommand.word, detail: String(localized: "Start fresh in this direction")))
        }
        if offersMainClear, !commands.contains(where: { $0.id == MainClearCommand.word }) { // a saved "clear" leaves it (#11410)
            commands.append(PromptCommand(MainClearCommand.word, detail: String(localized: "Clear the chat and start over")))
        }
        return commands
    }

    private var visibleSavedPrompts: [SavedPrompt] {
        #if os(iOS)
        guard savedPrompts.placementManager != nil else { return savedPrompts.prompts }
        guard savedPrompts.matchesDraft(key, model: model) else { return [] }
        let projection = savedPrompts.placements.projection
        return savedPrompts.prompts.filter { SavedPromptPlacement.visibility($0.id, in: projection) != .hidden }
        #else
        return savedPrompts.prompts
        #endif
    }

    #if os(iOS)
    private func fillSavedPrompt(_ id: String, epoch: Int, pinned: Bool) {
        guard (model.assistantCurrent == key || activePromptDraft == key), !covered,
              savedPrompts.matchesDraft(key, model: model),
              let replacement = savedPrompts.draftText(id, epoch: epoch, pinned: pinned) else { return }
        text = replacement
        slashPicked = replacement
        selection = TextSelection(insertionPoint: replacement.endIndex)
        focused = true
    }
    #endif

    private var composerOffersMaintenance: Bool {
        #if os(iOS)
        !assistantChrome
        #else
        true
        #endif
    }

    /// Quick messages and /clear in the + menu (`ComposerRow`, and an agent's in the shell).
    /// The main conversation's `/clear` stays in the "/" list; its + menu does not carry it (#18013).
    @ViewBuilder private var quickCommands: some View {
        Section("Quick Commands [Chat View c813e6]") {
            ForEach(SlashCommand.commands(loop: canLoop)) { cmd in
                Button {
                    if cmd.drafts { startDraft(cmd.text) } else { Task { await sendText(cmd.text) } }
                } label: { Label(cmd.title, systemImage: cmd.symbol) }
            }
            if !offersMainClear, canClear {
                Button(role: .destructive) { confirmClear = true } label: {
                    Label("Clear Context /clear", systemImage: Theme.Icon.clearContext)
                }
                .disabled(status.isActive || clearing)
            }
        }
    }

    /// `/permissions` where the page can switch this session's mode (#6513): a picked mode goes through `pickMode`.
    private var canPickPermissions: Bool {
        guard pickMode != nil, let s = model.session(key), SessionModes.offersPermissionsCommand(s) else { return false }
        return s.canSend || model.canEditStoppedClaudePermissionOrEffort(s)
    }

    /// The "/" list for the draft (`SlashMenu`): an agent's chat in the composers without the prompt bar's own menu,
    /// and the main conversation's, which adds `/clear` to those rows (#5100).
    /// `/model` only where typing it switches the model (`Session.takesModelCommand`): a runtime's session that takes a
    /// model through its menus would get the words as a message (#8144). `/permissions` where the mode can be switched
    /// here (#6513); another Persona conversation lists it alone, never an Agent's quick messages (#7996 review).
    /// The chat's skills follow (#6171): in Persona's conversations for "/" alone, in an Agent's once a word is typed
    /// (`SlashList.make`). Nothing here runs unless the draft starts with "/"; while the keyboard still composes
    /// (Pinyin's letters) the list follows the confirmed word.
    private var slashList: SlashList {
        guard focused, !slashDismissed, draftState.hasSlashPrefix else { return .closed }
        let draft = TypedText.confirmedFocused ?? text
        guard let query = SlashMenuRow.query(draft, picked: slashPicked) else { return .closed }
        let plain = usesShellComposer || StyleSpec.current.components != .beautiful
        let assistant = model.session(key)?.assistant == true
        let agentList = !shellChat && !assistant && plain
        // The prompt bar has its own "/" menu; this list is the shell's and the plain input line's.
        let mainList = isMainAssistantChat && plain
        let saved = plain ? visibleSavedPrompts : []
        let base: [SlashMenuRow]
        if assistant, !mainList {
            var rows = (!shellChat && plain && canPickPermissions) ? [SlashMenuRow.permissions] : []
            if plain, directionClear != nil { rows.append(.directionClear) }
            base = SlashMenuRow.matching(draft, in: rows + saved.map(SlashMenuRow.saved))
        } else {
            base = SlashMenuRow.slashRows(draft: draft, picked: slashPicked, showsList: agentList || mainList,
                                          model: model.session(key)?.takesModelCommand == true, permissions: canPickPermissions,
                                          loop: canLoop, agentClear: canClear && !status.isActive && !clearing, mainClear: offersMainClear,
                                          saved: saved, includeMaintenance: composerOffersMaintenance)
        }
        let skills = plain && skillSource != nil
            ? SlashList.Skills(phase: skillPicks.phase, matching: assistant || !query.isEmpty ? skillPicks.ranked(query) : [], bare: assistant,
                               complete: skillPicks.complete)
            : nil
        return SlashList.make(base: base, query: query, skills: skills)
    }

    /// Where this chat's skills come from (#6171): an Agent's session, or Persona's conversation on the launcher picked
    /// for its next message (`assistantLaunchers`, what the send names). The iPhone and iPad list them; the frozen Mac
    /// and visionOS composers do not.
    private var skillSource: SkillSource? {
        #if os(iOS)
        guard let session = model.session(key) else { return nil }
        if session.assistant {
            return SkillSource(route: .assistant(machine: key.machineRef, session: key.sessionID, launcher: model.assistantLaunchers[key]),
                               manager: session.manager ?? model.assistantItemManagers[key])
        }
        return SkillSource(route: .session(key), manager: session.manager)
        #else
        return nil
        #endif
    }

    /// The catalog to read while the "/" list is up: once each time it opens, never per keystroke.
    private var slashSkillRequest: SkillSource? {
        guard focused, !slashDismissed, draftState.hasSlashPrefix else { return nil }
        return skillSource
    }

    /// A "/" row picked: its text in the box to send or edit, as on the web; an agent's /clear asks first, as the + menu's.
    /// The main conversation's /clear runs at once; /permissions opens the mode list (#6513).
    private func pickSlash(_ row: SlashMenuRow, promptEpoch: Int) {
        if let skill = row.skill {
            // A skill goes over the box, as the web's pick (#6171): the "/word" typed for it leaves.
            quoteMention(.skill(skill))
            text = ""
            selection = TextSelection(insertionPoint: text.endIndex)
            focused = true
            return
        }
        #if os(iOS)
        if let id = row.savedID {
            fillSavedPrompt(id, epoch: promptEpoch, pinned: false)
            return
        }
        #endif
        if row == .directionClear, let action = directionClear {
            text = ""
            action.start()
            return
        }
        if row == .permissions {
            text = ""
            showPermissions = true
            return
        }
        if row == .clear {
            text = ""
            if offersMainClear { Task { await runMainClear() } } else { confirmClear = true }
            return
        }
        text = row.text
        slashPicked = row.text
        selection = TextSelection(insertionPoint: row.text.endIndex)
        focused = true
    }

    /// The `@word` before the caret, for the @ list (`ComposerMentionMenu`, #2319): in the shell's composer while it has
    /// the keyboard, an agent's chat and Persona's alike, as on the web.
    private var mentionToken: MentionToken? {
        guard focused, draftState.hasMentionTrigger,
              usesShellComposer || (StyleSpec.current.components != .beautiful && offersRoleMentions) else { return nil }
        if TypedText.composingFocused { return nil } // Pinyin still marked: the list waits for the confirmed words
        return MentionToken.at(text, selection: selection)
    }

    /// The @word whose list is up: the keyboard's, unless Escape or a swipe down put its list away. Hiding the keyboard,
    /// deleting the @, sending and another conversation close it with the @word itself.
    private var mentionShown: MentionToken? {
        mentionToken.flatMap { mentionKeys.shows($0) ? $0 : nil }
    }

    /// The field's ↑ ↓ Return and Escape while the @ list is up (`MentionMenuKeys`), or Escape while the "/" list is up.
    private var mentionListKeys: ComposerListKeys? {
        mentionShown.map { ComposerListKeys(keys: mentionKeys, token: $0) }
    }

    private var activeListKeys: ComposerListKeys? {
        if let mentionListKeys { return mentionListKeys }
        guard !slashList.isEmpty else { return nil }
        return ComposerListKeys(dismissID: "slash") {
            withAnimation(Theme.Motion.standard) { slashDismissed = true }
        }
    }

    /// What the @ list offers here: this chat's files and its session's folder, then Persona's workspaces and the other
    /// sessions. The frozen Mac and visionOS composers keep their existing resources.
    private var mentionSource: MentionSource {
        let session = model.session(key)
        #if os(iOS)
        let filter = mentionFilter
        #else
        let filter: MentionSource.Filter? = nil
        #endif
        let directions: MentionSource.Directions?
        if filter == nil, usesShellComposer, offersWorkspaceMentions, session?.inSpace == false {
            directions = .init(manager: session?.manager ?? model.assistantItemManagers[key] ?? model.namedMachine(key.machineRef)?.manager)
        } else {
            directions = nil
        }
        return MentionSource(machine: key.machineRef, cwd: session?.cwd,
                             files: { MentionRows.usedPaths(model.chat(key).items) }, except: key,
                             workspaces: filter == nil && offersWorkspaceMentions, roles: filter == nil && offersRoleMentions,
                             rolesOnly: !usesShellComposer, directions: directions, filter: filter,
                             // Persona's conversation: its tasks lead the list (they had a panel of their own above it).
                             tasks: filter == nil && assistantChrome && usesShellComposer ? key.sessionID : nil,
                             itemManager: itemManager,
                             skills: filter == nil && usesShellComposer ? skillSource : nil)
    }

    private var offersRoleMentions: Bool { model.collaborationRolesEnabled(for: key) }

    private var offersWorkspaceMentions: Bool {
        #if os(iOS)
        return uploadDest == nil && model.session(key)?.assistant == true
        #else
        return false
        #endif
    }

    /// The + menu's Mention: `@` at the caret, which opens the @ list (the web's @ button beside +).
    private var mentionMenuItem: some View {
        Button { typeMention() } label: { Label("Mention a File or Session", systemImage: Theme.Icon.mention).lineLimit(1) }
            .accessibilityIdentifier("composer-menu-mention")
    }

    #if os(iOS)
    private func reference(_ action: AttachContextAction) {
        typeMention()
        mentionFilter = action.filter
    }
    #endif

    private func typeMention() {
        #if os(iOS)
        mentionFilter = nil
        #endif
        // An unfocused field's selection is stale (a restored draft's): then at the end.
        let caret = focused ? PathInsert.range(selection, in: text)?.lowerBound : nil
        let r = MentionToken.typing(in: text, caret: caret ?? text.utf16.count)
        text = r.text
        selection = .cursor(utf16: r.caret, in: text)
        focused = true
    }

    /// A reference picked in the @ list: its context sits in the composer, once.
    private func quoteMention(_ ref: ContextRef) {
        guard let updated = ContextRef.addingMention(ref, to: contexts.wrappedValue) else { return }
        contexts.wrappedValue = updated
    }

    /// Effort and permission mode can change: Claude Code, the assistant, and stopped resumable Claude sessions (#28681).
    private var setsModes: Bool {
        guard let s = model.session(key) else { return false }
        return s.canSend ? s.canChangeModes : model.canEditStoppedClaudePermissionOrEffort(s)
    }

    /// Only the effort can change: a Codex thread on its app-server (`Session.setsEffortOnly`).
    private var setsEffortOnly: Bool { model.session(key)?.setsEffortOnly == true }

    /// Running terminal Agent can switch between Claude Code and Codex (`SwitchAccess`, #23393).
    private var canSwitchEngine: Bool {
        #if canImport(PersonaAgentSwitch)
        !assistantChrome && AgentSwitchAdapter.isEligible(model.session(key), hubFeatures: model.features(key.group))
        #else
        false
        #endif
    }

    /// The model button's title; with nothing to show or pick, no button. The main conversation names its *effective*
    /// model (pick > Main chat default > running), so a hub-side change shows after the picker refreshes (#6542).
    private var modesTitle: SessionModes.ComposerTitle? {
        let effort = setsModes || setsEffortOnly
        if let name = assistantEffectiveName {
            return SessionModes.composerTitle(model: name, effort: effort ? SessionModes.effortLabel(SessionModes.explicitEffort(model.session(key)?.effort)) : nil)
        }
        return SessionModesMenu.title(model.session(key), setsModes: effort)
            ?? (effort || canPickModel || canSwitchEngine ? .init(model: model.session(key)?.agentLabel ?? String(localized: "Model [Assistant View c98e11]")) : nil)
    }

    #if os(iOS)
    /// The quick control is a different presentation of the effort rows, never a second set of levels.
    @inline(never) private var phoneEffortSource: PhoneEffortSource? {
        guard phoneComposer, !covered, allowsSend, gate == nil, setsModes,
              let s = model.session(key), s.assistant, s.canSend, !s.unlisted, !s.inSpace,
              s.pendingEffort == nil, s.pendingModel == nil, model.offlineAgent(s) == nil,
              let (effective, response) = resolveAssistantEffective(), !effective.launcher.isEmpty,
              s.launcher == effective.launcher || s.modelPick?.launcher == effective.launcher || response?.default?.launcher == effective.launcher,
              let id = effective.model ?? response?.launchers.first(where: { $0.name == effective.launcher })?.model, !id.isEmpty,
              let current = SessionModes.explicitEffort(s.effort),
              model.assistantCurrent == key, let scope = model.phoneChats.scope else { return nil }
        // A pick for the next turn must not borrow a different running model's levels.
        let launcher = effective.launcher
        let same = launcher == s.launcher && id == s.shownModel
        return PhoneEffortSource(key: key, scope: scope.suffix, machine: s.executionMachineRef, manager: s.manager,
                                 revision: model.assistantLauncherRequestRevision, launcher: launcher, model: id,
                                 selected: current, levels: same ? s.efforts : nil)
    }

    @inline(never) private func applyPhoneEffort(_ source: PhoneEffortSource, _ level: String) {
        guard source == phoneEffortSource, level != source.selected,
              let s = model.latest(key), s.canSend, s.canChangeModes, s.pendingEffort == nil,
              s.pendingModel == nil, s.effort == source.selected, model.effortRequests[key] == nil else { return }
        if let queued = SessionModes.queuedEffortPick(s, effort: level, list: runningModels) {
            Task { await model.applyQueuedPick(key, queued) }
        } else {
            Task { await model.setModes(key, effort: level) }
        }
    }
    #endif

    /// The @ menu: files this chat's tools touched, then other agents' sessions.
    private func mentions() -> [PromptSource] {
        PromptItems.files(model.chat(key).items, cwd: model.session(key)?.cwd ?? "")
            + PromptItems.sessions(model.sessionsNow, except: key)
    }

    /// Claude's suggested next message, while the box is empty and the agent waits.
    private var suggestion: String? {
        guard !status.isActive, draftState.isEmpty, images.isEmpty, videos.items.isEmpty, let s = model.session(key)?.suggestion, !s.isEmpty else { return nil }
        return s
    }

    private var contexts: Binding<[ContextRef]> {
        Binding(get: { model.composerContexts[key] ?? [] }, set: { model.setComposerContexts($0, for: key) })
    }

    private var comments: Binding<[MessageComment]> {
        Binding(get: { model.composerComments[key] ?? [] }, set: { model.setComposerComments($0, for: key) })
    }

    /// The notes over the box, the attachments and the box itself (`body` adds what happens around them). In a voice
    /// call the voice bar takes the box's place (docs/assistant/voice.md 6.2); what goes with a typed message waits, kept.
    private var composerStack: some View {
        composerNotes
            #if os(iOS)
            .onAppear { activePromptDraft = key }
            .onChange(of: key) { activePromptDraft = key }
            .onDisappear { activePromptDraft = nil }
            #endif
            .readinessSheets($failureRoute)
            .modifier(MainReadinessRefresh(enabled: isMain))
    }

    /// This chat offers Claude Code's ultracode switch (#1307).
    private var ultracodeOffered: Bool { Ultracode.offered(model.session(key), features: model.features(key.group)) }

    /// Persona's main conversation: it carries the readiness card and the send gate (as the web, `useReadinessGate`).
    private var isMain: Bool { model.assistantMain == key && model.session(key)?.assistant == true }

    /// Clear context (#5100): the main conversation's only command, when the hub can. A turn does not hide it.
    private var offersMainClear: Bool { model.canClearMain(key) }

    private var directionClear: DirectionClearAction? {
        #if os(iOS)
        guard assistantChrome, model.assistantLeaders.contains(key.sessionID),
              model.features(key.group).contains(DirectionClearAction.feature),
              let action = model.existingChat(key)?.directionClear, action.offered else { return nil }
        return action
        #else
        return nil
        #endif
    }

    private func startDirectionClear(_ raw: String) -> Bool {
        guard let action = directionClear, MainClearCommand.isCommand(raw, attachments: ridingAlong) else { return false }
        if action.canRetry { action.retry() } else { action.start() }
        clearSentDraft(ifMatching: raw)
        return true
    }

    /// Photos, files, videos, quotes and comments: `/clear` with any of them is a message.
    private var ridingAlong: Int {
        images.count + held.ready.count + videos.items.count + (model.composerContexts[key]?.count ?? 0) + (model.composerComments[key]?.count ?? 0)
    }

    /// Clears the main conversation. On a failure, `/clear` is back in the box.
    private func runMainClear() async {
        if model.mainClearNeedsConfirmation() {
            confirmMainClear = true
            return
        }
        await performMainClear()
    }

    private func performMainClear() async {
        selection = nil
        text = ""
        let ok = await model.clearMainContext()
        if !ok { text = MainClearCommand.word }
    }

    /// The main conversation cannot answer yet: send goes to what is missing, the draft stays.
    private var gate: SendGate? { isMain && !status.isActive ? model.readinessGate(route: $failureRoute, pickModel: openAssistantModel) : nil }

    private var composerNotes: some View {
        let voice = model.voice
        let inCall = voice?.isLive(on: key) ?? false
        let session = model.session(key)
        // Keep the ordinary placeholder for Steer. Only the send path needs to inspect pending cards.
        let showQueueHint = status.isActive && session.flatMap { model.followUpPreference(for: $0) } != true
        let showsUltracodeLost = session.map { Ultracode.lostShown($0, features: model.features(key.group)) } == true
        let showsAgyQuota = !status.isActive && session.map(AgyQuotaNotice.applies) == true
        let showsModelFallback = session.flatMap { ModelFallbackText.card($0, headless: $0.assistant == true) } != nil
        let showsVoiceEnded = voice != nil && !inCall && voice?.showsEnded(on: key) == true
        let activeSuggestion = inCall ? nil : suggestion
        let assistantConversation = AssistantModelChoice.isAssistantConversation(
            pageIsAssistant: assistantChrome, isMain: isMainAssistantChat, sessionAssistant: session?.assistant == true)
        let autoResumeStopped = canAutoResumeStopped
        let advisory: ComposerAdvisoryBanner? = assistantChrome ? ComposerBannerCoordinator.advisory(for: .init(
            critical: .init(
                stoppedAgent: session?.isStopped == true && !autoResumeStopped,
                terminalOnly: session?.isTerminalOnly == true,
                readOnlySource: session?.canSend == false && !autoResumeStopped && session?.sourceSubtitle != nil,
                missingSession: session == nil && model.missingSessionReason(key) != nil,
                liveRetry: model.liveRetry(key) != nil,
                offlineAgent: offlineManager == nil && session.flatMap { model.offlineAgent($0) } != nil,
                managerOffline: offlineManager != nil,
                startingOrError: session.map { $0.starting == true || $0.startError != nil } == true,
                attention: session.map { !($0.attentionReason ?? "").isEmpty && $0.state == .needsYou } == true,
                failure: session.map { !($0.failureReason ?? "").isEmpty && !status.isActive && retried != $0.failureReason } == true,
                readinessOrFailure: isMain
                    ? (model.readiness.failure != nil || model.readiness.homeCardStep != nil
                       || model.readiness.probeError != nil || model.readiness.probe != nil)
                    : (session?.assistant == true && model.readiness.failure != nil),
                pendingConfirmation: !model.interactions(for: key).isEmpty,
                backgroundTasksBlocked: session?.undelivered?.contains(where: \.isBackgroundBlocked) == true
            ),
            advisories: .init(
                modelFallback: showsModelFallback && !showsAgyQuota,
                ultracodeLost: showsUltracodeLost,
                compaction: model.compactionNote(key) != nil,
                pushHealth: isMain && PushHealthStore.shared.notice(group: key.group) != nil,
                tabsMoved: isMain && TabBarNotice.waiting(shell: shell),
                voiceEnded: showsVoiceEnded,
                suggestion: activeSuggestion != nil
            )
        )) : nil
        let allowAdvisory: (ComposerAdvisoryBanner) -> Bool = { banner in
            !assistantChrome || advisory == banner
        }
        return VStack(spacing: Theme.Space.s) {
            // Critical prompts below are never gated or suppressed by advisory arbitration.
            if !assistantConversation { SessionLiveRetryNote(key: key) }
            BackgroundTasksBlockerBanner(key: key)
            if offlineManager == nil, let session, let away = model.offlineAgent(session) {
                Text(verbatim: away.line)
                    .font(Theme.Font.caption).foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .accessibilityIdentifier("chat-offline-agent")
            }
            if let m = offlineManager {
                ManagerOfflineNote(manager: m)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            } else if let s = session, s.starting == true || s.startError != nil {
                StartingNote(error: s.startError, agent: s.agentLabel, coded: s.startErrorCode?.isEmpty == false)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
                SessionShellQuestion(session: s)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            } else if let s = session, let reason = s.attentionReason, !reason.isEmpty, s.state == .needsYou {
                AttentionNote(reason: reason, link: s.externalLink, key: key)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            } else if let s = session, let reason = s.failureReason, !reason.isEmpty, !status.isActive,
                      retried != reason {
                // Continue alone (not what is in the box); the note goes at once and stays gone for this notice, while the
                // host takes the message and the list catches up.
                FailureNote(reason: reason, link: s.externalLink) {
                    retried = reason
                    model.sendNow(key, text: "继续") // i18n-ignore
                }
                .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            // Live in another engine too (docs/integrations/engines.md "Host sets"): this one owns it, as the web says.
            if let s = session, !s.assistant, let hosts = s.alsoOpenIn {
                AlsoOpenNote(hosts: hosts)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            #if canImport(PersonaAgentSwitch)
            if !assistantChrome {
                AgentSwitchStatusBanner(key: key, openPicker: { showSwitchAgent = true })
            }
            #endif
            if isMain {
                // The main conversation: what it still needs, or a refused send (docs/assistant/onboarding.md 4.4, 5.2).
                ReadinessHomeCard(key: key, pickModel: openAssistantModel, route: $failureRoute)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            } else if session?.assistant == true, let f = model.readiness.failure {
                CodedFailureCard(failure: f, route: $failureRoute)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            // Secondary advisory banners share a single slot in Assistant conversations (`ComposerBannerCoordinator`).
            // A resume turned ultracode off (#1307): one line to turn it back on, or dismiss.
            if allowAdvisory(.ultracodeLost), let s = session, showsUltracodeLost {
                UltracodeLostNote(key: key, session: s)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            // After an upstream refusal the session runs on a fallback model (#4489): which, and the way back.
            if showsAgyQuota, let s = session {
                AgyQuotaNotice(key: key, session: s,
                               pickAccount: s.canSend && assistantModelPickAvailable ? pickAgyAccount : nil)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            } else if allowAdvisory(.modelFallback), let s = session, s.modelFallback != nil {
                ModelFallbackCard(key: key, session: s, working: status.isActive)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            if isMain, allowAdvisory(.tabsMoved) {
                TabBarNotice() // the first time the places are along the foot (#24480)
            }
            if isMain, allowAdvisory(.pushHealth) {
                PushHealthNotice(group: key.group)
            }
            if allowAdvisory(.compaction) {
                CompactionSlot(key: key) // an assistant conversation's Compact context (#1762)
            }
            if canLoop, draftState.isLoopDraft {
                ComposerLoopDraftHint(draft: draftState)
            }
            if allowAdvisory(.suggestion), let activeSuggestion {
                SuggestionPill(text: activeSuggestion, risky: session?.suggestionRisky == true) {
                    text = activeSuggestion
                    selection = TextSelection(insertionPoint: activeSuggestion.endIndex) // keep typing after it
                    focused = true
                } send: {
                    Task { await sendText(activeSuggestion) }
                }
                .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            if !inCall {
                if !files.items.isEmpty { FileAttachmentsBar(files: files) }
                if !videos.items.isEmpty { VideoAttachmentsBar(videos: videos) }
                if !images.isEmpty {
                    ComposerImages.editable(held) // a tap marks it up before sending
                }
                #if os(iOS)
                if !(model.composerComments[key] ?? []).isEmpty {
                    CommentCardsRow(comments: comments)
                        .transition(.move(edge: .bottom).combined(with: .opacity))
                }
                #endif
                // In the stack, not over it: the composer sits in its own hosting controller, which takes no touches
                // outside its bounds (#518).
                let slash = slashList
                if !slash.isEmpty {
                    let epoch = savedPrompts.epoch
                    SlashMenu(rows: slash.rows, status: slash.status, dismiss: { withAnimation(Theme.Motion.standard) { slashDismissed = true } }) {
                        pickSlash($0, promptEpoch: epoch)
                    }
                    .transition(.move(edge: .bottom).combined(with: .opacity))
                }
                if let token = mentionShown {
                    ComposerMentionMenu(token: token, text: textBinding, selection: selectionBinding, source: mentionSource, keys: mentionKeys,
                                        quote: quoteMention)
                        .transition(.move(edge: .bottom).combined(with: .opacity))
                }
            }
            // A call that ended by itself: 「语音已结束 · 继续」 over the box, until the page goes (docs/assistant/voice.md 1.2 L).
            if allowAdvisory(.voiceEnded), let voice, showsVoiceEnded {
                voice.endedLine(key: key)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            if let voice, inCall {
                voice.bar(key: key, label: nil)
                    .transition(.opacity)
            } else {
                #if os(iOS)
                // On iOS `ChatComposerKind.card` is always `true`, so iOS compiles directly to `ComposerShellHost`
                // without retaining unreachable `PromptComposer` / `ComposerRow` branches.
                ComposerShellHost(draft: draftState, selectionBox: selectionBox, writeDraft: { applyTypedDraft($0) },
                                  placeholder: showQueueHint ? String(localized: "Add a note (queued)")
                                      : (suggestion ?? assistantPlaceholder),
                                  showsFieldHoldPrompt: !showQueueHint && suggestion == nil,
                                  focused: $shellFocused, canSend: canSend,
                                  hasAttachments: hasAttachments,
                                  stop: status.isActive && session?.canInterrupt == true ? { Task { await model.interrupt(key) } } : nil,
                                  voice: voiceEntry,
                                  voiceLabel: model.voice?.iconLabel(key),
                                  modesTitle: modesTitle,
                                  modesDisclosure: assistantModelPickAvailable,
                                  quotes: contexts,
                                  gate: gate,
                                  openAttach: attachOpener,
                                  glows: glowsWhileReplying,
                                  dictationHints: { [model, key] in DictationLanguage.ownerTexts(model.chat(key).items) },
                                  dictationRequest: floatingController?.pendingDictationRequest,
                                  takeDictation: floatingController.map { controller in { controller.takeDictation($0) } },
                                  onDictationActiveChange: floatingController.map { controller in
                                      { active in
                                          controller.isDictating = active
                                      }
                                  },
                                  pasteImage: { add($0) },
                                  send: { deliverOrGate() }) {
                    // The iPhone's tap opens the panel, its touch and hold this menu; the iPad's + is the menu, with
                    // Photos and Files first.
                    let filesPlacement = composerPlacement?.deviceVisibility(of: ComposerActionPlacement.attachLocal.id)
                    if attachOpener == nil || filesPlacement == .more {
                        Section {
                            if attachOpener == nil {
                                Button { showPhotos = true } label: { Label("Photos", systemImage: Theme.Icon.photos) }
                            }
                            if filesPlacement == nil || filesPlacement == .more {
                                Button { showFiles = true } label: { Label("Files", systemImage: Theme.Icon.file) }
                                    .accessibilityIdentifier("composer-menu-files")
                            }
                        }
                    }
                    AttachMenuItems(sections: attachMenuSections)
                } modes: {
                    SessionModesMenu(key: key, session: session, picksModel: canPickModel, setsModes: setsModes,
                                     setsEffortOnly: setsEffortOnly, mainConversation: isMainAssistantChat,
                                     otherModel: canPickModel ? { typingModel = true } : nil,
                                     assistantPick: openAssistantModel,
                                     assistantModelName: assistantEffectiveName, pick: pickMode,
                                     switchAgent: canSwitchEngine ? {
                                         #if canImport(PersonaAgentSwitch)
                                         showSwitchAgent = true
                                         #endif
                                     } : nil,
                                     // Read here, not in the menu: it is drawn apart and compared (#29052).
                                     shown: .read(model, key: key, session: session))
                } top: {
                    if assistantChrome { ComposerTopSlot(key: key) }
                    if !covered, allowsSend {
                        PinnedSavedPromptRow(key: key) { id, epoch in fillSavedPrompt(id, epoch: epoch, pinned: true) }
                    }
                    ComposerAttachmentShortcuts(placement: composerPlacement, files: { showFiles = true }, mention: reference)
                }
                .modifier(PhoneEffortMenu(source: phoneEffortSource, apply: applyPhoneEffort))
                .environment(\.composerPlacement, composerPlacement)
                .environment(\.composerListKeys, activeListKeys)
                #else
                if usesShellComposer {
                    ComposerShellHost(draft: draftState, selectionBox: selectionBox, writeDraft: { applyTypedDraft($0) },
                                      placeholder: showQueueHint ? String(localized: "Add a note (queued)")
                                          : (suggestion ?? assistantPlaceholder),
                                      showsFieldHoldPrompt: !showQueueHint && suggestion == nil,
                                      focused: $fieldFocused, canSend: canSend,
                                      hasAttachments: hasAttachments,
                                      stop: status.isActive && session?.canInterrupt == true ? { Task { await model.interrupt(key) } } : nil,
                                      voice: voiceEntry,
                                      voiceLabel: model.voice?.iconLabel(key),
                                      modesTitle: modesTitle,
                                      modesDisclosure: assistantModelPickAvailable,
                                      quotes: contexts,
                                      gate: gate,
                                      openAttach: attachOpener,
                                      glows: glowsWhileReplying,
                                      dictationHints: { [model, key] in DictationLanguage.ownerTexts(model.chat(key).items) },
                                      dictationRequest: nil,
                                      takeDictation: nil,
                                      onDictationActiveChange: nil,
                                      pasteImage: { add($0) },
                                      send: { deliverOrGate() }) {
                        Button { showPhotos = true } label: { Label("Photos", systemImage: Theme.Icon.photos) }
                        if CameraPicker.isAvailable {
                            Button { showCamera = true } label: { Label("Take Photo [Chat View 6e3a10]", systemImage: Theme.Icon.camera) }
                        }
                        moduleMenuItems
                        Button { showFiles = true } label: { Label("Files", systemImage: Theme.Icon.file) }
                        mentionMenuItem
                        voiceMenuItem
                        extensionPrompts
                        if !shellChat || offersMainClear { quickCommands }
                    } modes: {
                        SessionModesMenu(key: key, session: session, picksModel: canPickModel, setsModes: setsModes,
                                         setsEffortOnly: setsEffortOnly, mainConversation: isMainAssistantChat,
                                         otherModel: canPickModel ? { typingModel = true } : nil,
                                         assistantPick: openAssistantModel,
                                         assistantModelName: assistantEffectiveName, pick: pickMode,
                                         switchAgent: canSwitchEngine ? {
                                             #if canImport(PersonaAgentSwitch)
                                             showSwitchAgent = true
                                             #endif
                                         } : nil,
                                         shown: .read(model, key: key, session: session))
                    } top: {
                        if assistantChrome { ComposerTopSlot(key: key) }
                    }
                    .environment(\.composerListKeys, activeListKeys)
                } else if StyleSpec.current.components == .beautiful {
                    // The BeautifulUI style's prompt bar; every other style keeps the original input line. Its direct
                    // model action opens the main chat's Change Model sheet, including on macOS (#6542).
                    PromptComposer(placeholder: showQueueHint ? String(localized: "Add a note (queued)") : (suggestion ?? placeholder ?? String(localized: "Message Claude")),
                                   text: textBinding, selection: selectionBinding, focused: $fieldFocused,
                                   hasAttachments: hasAttachments,
                                   disabled: isResumingStopped,
                                   stop: status.isActive && model.session(key)?.canInterrupt == true ? { Task { await model.interrupt(key) } } : nil,
                                   attach: PromptItems.attachments(camera: CameraPicker.isAvailable, modules: Modules.registry.composerActions)
                                       + (model.voice?.listsVoiceChat == true ? [PromptItems.voice] : []),
                                   offersRoles: offersRoleMentions,
                                   mentions: mentions,
                                   commands: promptCommands,
                                   models: canPickModel ? PromptItems.composerModels(running: model.session(key)?.shownModel, list: runningModels) : [],
                                   modelID: PromptItems.runningModelID(model.session(key)?.shownModel, list: runningModels),
                                   assistantModelName: assistantModelPickAvailable ? (assistantEffectiveName ?? String(localized: "Change Model…")) : nil,
                                   assistantPick: openAssistantModel,
                                   pickModel: { id in
                                       let currentSession = model.session(key)
                                       let pick = PromptItems.modelPick(id, running: currentSession?.shownModel, list: runningModels)
                                       // while it works, on a node that keeps the pick for after the turn (#38346)
                                       if pick != .typeID, let queued = SessionModes.queuedPick(currentSession, model: id, effort: SessionModes.keptEffort(current: currentSession?.effort, targetID: id, list: runningModels), list: runningModels) {
                                           Task { await model.applyQueuedPick(key, queued) }
                                           return
                                       }
                                       switch pick {
                                       case .typeID: typingModel = true // #1644: through …/modes
                                       case .keep: break
                                       // a session whose node takes the model (#6294) or a stopped Claude session (#28681): through …/modes, never as a message
                                       case .send where currentSession?.sendsModelViaModes == true:
                                           let keptEffort = SessionModes.keptEffort(current: currentSession?.effort, targetID: id, list: runningModels)
                                           Task {
                                               if currentSession?.canEditStoppedClaudeModel == true {
                                                   _ = await model.setModes(key, effort: keptEffort, model: id)
                                               } else {
                                                   let applied = await model.setModes(key, model: id)
                                                   if applied, let keptEffort {
                                                       await model.setModes(key, effort: keptEffort)
                                                   }
                                               }
                                           }
                                       case .send(let text): model.sendNow(key, text: text, images: []) // photos and quotes stay for the message
                                       }
                                   },
                                   onAttach: { source in
                                       // A PhotosPicker cannot present from inside the menu: these sheets hang off the composer.
                                       if let action = Modules.registry.composerAction(id: source.id) { moduleSheet = action; return }
                                       switch source.id {
                                       case "photo": showPhotos = true
                                       case "camera": showCamera = true
                                       case PromptItems.voice.id: startVoice()
                                       default: showFiles = true
                                       }
                                   },
                                   onMention: { source in
                                       guard let ref = PromptItems.quote(source, in: model.sessionsNow) else { return false }
                                       contexts.wrappedValue.append(ref)
                                       return true
                                   },
                                   onCommand: { command in
                                       // by id: a saved prompt of the same name types its text (#11410)
                                       switch PromptItems.ownCommand(command, permissions: canPickPermissions) {
                                       case .loop:
                                           Task { @MainActor in startDraft(SlashCommand.loop.text) }
                                       case .permissions: showPermissions = true
                                       case .clear:
                                           if let action = directionClear { action.start() }
                                           else if offersMainClear { Task { await runMainClear() } }
                                           else if canClear { confirmClear = true }
                                       case nil: return false
                                       }
                                       return true
                                   },
                                   quotes: contexts,
                                   pasteImage: { add($0) },
                                   send: { // the bar clears the draft right after
                                       let t = text
                                       if startDirectionClear(t) { return }
                                       if offersMainClear, MainClearCommand.isCommand(t, attachments: ridingAlong) {
                                           if model.mainClearNeedsConfirmation() {
                                               confirmMainClear = true
                                               Task { @MainActor in text = t }
                                               return
                                           }
                                           Task {
                                               let ok = await model.clearMainContext()
                                               if !ok { text = t }
                                           }
                                           return
                                       }
                                       if let gate { gate.action(); Task { @MainActor in text = t }; return } // the draft stays
                                       if held.busy { return holdForUploads(restoring: t) }
                                       Task {
                                           let accepted = await sendText(t, draftClearedByBar: true)
                                           if !accepted, model.restoreUnsentDraft(t, for: key) { selection = nil }
                                       }
                                   })
                } else {
                    ComposerRow(placeholder: showQueueHint ? String(localized: "Add a note (queued)") : (suggestion ?? placeholder ?? String(localized: "Message Claude")),
                                text: textBinding, selection: selectionBinding, focused: $fieldFocused, canSend: canSend,
                                stop: status.isActive && model.session(key)?.canInterrupt == true ? { Task { await model.interrupt(key) } } : nil,
                                send: { deliverOrGate() }, quotes: contexts,
                                gate: gate, pasteImage: { add($0) }) {
                        // A PhotosPicker inside a Menu never presents (the menu dismisses first): present it from here.
                        Button { showPhotos = true } label: { Label("Photos", systemImage: Theme.Icon.photos) }
                        if CameraPicker.isAvailable {
                            Button { showCamera = true } label: { Label("Take Photo [Chat View 6e3a10]", systemImage: Theme.Icon.camera) }
                        }
                        moduleMenuItems
                        Button { showFiles = true } label: { Label("Files", systemImage: Theme.Icon.file) }
                        voiceMenuItem
                        extensionPrompts
                        quickCommands
                    }
                }
                #endif
            }
        }
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("Composer")
        #endif
        let stage0 = applyComposerShell()
        let stage1 = applyComposerStateObservers(stage0)
        let stage2 = applyComposerDialogsAndPickers(stage1)
        return applyComposerSheetsAndSync(stage2)
    }

    @inline(never) private func applyComposerShell() -> AnyView {
        // Split across `@inline(never)` stages so Swift type-checking (#2539) and Debug stack frames
        // (`MainPagesStackTests`) stay well below budget without redundant nested `AnyView` wrappers.
        composerStack
        .disabled(!allowsSend)
        // Scene-phase-gated polling and voice support live in an isolated background child so pulling down
        // Notification Center / Control Center or backgrounding never redraws the entire `Composer` (#48751).
        .background {
            ComposerScenePhaseDriver(
                key: key,
                declarations: declarations,
                ultracodeOffered: ultracodeOffered,
                voiceOffered: { voiceEntry != nil },
                startVoice: { startVoice(inApp: true) }
            )
        }
        #if DEBUG
        .task { // `-showSampleQuotes YES`: a page's text and another session quoted over the box (#986, screenshots)
            guard UserDefaults.standard.bool(forKey: "showSampleQuotes") else { return }
            try? await Task.sleep(for: .seconds(3))
            let have = contexts.wrappedValue
            contexts.wrappedValue += ContextRef.samples.filter { s in !have.contains { $0.url == s.url } } // the task may run again
        }
        .task(id: key) { // `-showSampleBackgroundBlockerError YES`: preview an inline refusal on the background-blocker banner (#25101, screenshots)
            guard UserDefaults.standard.bool(forKey: "showSampleBackgroundBlockerError") else { return }
            for _ in 0..<40 where model.session(key)?.undelivered?.contains(where: \.isBackgroundBlocked) != true {
                try? await Task.sleep(for: .milliseconds(250))
            }
            guard model.session(key)?.undelivered?.contains(where: \.isBackgroundBlocked) == true else { return }
            model.stopBackgroundUndeliveredErrors[key] = UndeliveredMessage.stopBackgroundTasksRefusalMessage(
                for: APIError(status: 409, message: "unknown method assistant.stop_background_tasks", fields: ["code": "unknown_method"])
            )
        }
        #if os(iOS)
        .task { // `-showSampleComments YES`: a review's two code comments and a page's element over the box (#151, screenshots)
            guard UserDefaults.standard.bool(forKey: "showSampleComments") else { return }
            try? await Task.sleep(for: .seconds(3))
            if comments.wrappedValue.isEmpty { comments.wrappedValue = MessageComment.samples }
        }
        #endif
        .task { // `-openSlashMenu YES`: "/" in the box and its list open, for screenshots; `-openSlashMenu /re`: that draft
            guard let draft = UserDefaults.standard.string(forKey: "openSlashMenu") else { return }
            try? await Task.sleep(for: .seconds(4))
            text = draft.hasPrefix("/") ? draft : "/"
            selection = .cursor(utf16: text.utf16.count, in: text)
            focused = true
        }
        .task { // `-openPermissionModes YES`: the mode list `/permissions` opens (#6513), for screenshots
            guard UserDefaults.standard.bool(forKey: "openPermissionModes") else { return }
            try? await Task.sleep(for: .seconds(4))
            for _ in 0..<20 where !canPickPermissions { try? await Task.sleep(for: .seconds(1)) } // the session list loads
            if canPickPermissions { showPermissions = true }
        }
        .task { // `-openMentionMenu @Sources/`: that draft ("@" for any other value) with the keyboard up and its @ list open (#2319, screenshots)
            guard let draft = UserDefaults.standard.string(forKey: "openMentionMenu") else { return }
            try? await Task.sleep(for: .seconds(4))
            text = draft.hasPrefix("@") ? draft : "@"
            selection = .cursor(utf16: text.utf16.count, in: text)
            focused = true
        }
        .task { // `-showLoopDraft "/loop 10m check CI"`: that draft in the box, with its line (#2601, screenshots)
            guard let draft = UserDefaults.standard.string(forKey: "showLoopDraft") else { return }
            try? await Task.sleep(for: .seconds(4))
            for _ in 0..<20 where !canLoop { try? await Task.sleep(for: .seconds(1)) } // the session list loads
            if canLoop { text = draft }
        }
        .task { // `-focusComposer YES`: the keyboard up, for screenshots of the chat while typing
            if UserDefaults.standard.bool(forKey: "focusComposer") {
                try? await Task.sleep(for: .seconds(6))
                focused = true
            }
        }
        #endif
        .stackSegment()
    }

    @inline(never) private func applyComposerStateObservers(_ base: AnyView) -> AnyView {
        base
        .animation(Theme.Motion.standard, value: suggestion)
        .animation(Theme.Motion.standard, value: slashList.isEmpty)
        .animation(Theme.Motion.standard, value: mentionShown == nil)
        .preference(key: MentionMenuOpen.self, value: mentionShown != nil || !slashList.isEmpty)
        // The chat's skills, read each time the "/" list opens (#6171); an answer after it closed changes nothing.
        .task(id: slashSkillRequest) {
            guard let request = slashSkillRequest else { return }
            await skillPicks.load(request, api: model.api(request.group), cache: model.link(request.group)?.skillCatalogs)
        }
        // Another @word, or none (deleted, sent, the keyboard gone): a list put away for the last one opens again.
        .onChange(of: mentionToken?.start) { _, start in
            // Marked text hides the list without ending its @word: a list put away stays away once the words are confirmed.
            if !TypedText.composingFocused { mentionKeys.follow(start) }
        }
        .onChange(of: draftState.hasSlashPrefix) { _, hasSlash in
            if !hasSlash, slashDismissed { slashDismissed = false }
        }
        .onChange(of: key) { _, _ in
            mentionKeys.follow(nil)
            if slashDismissed { slashDismissed = false }
        }
        .onChange(of: focused) { _, f in
            if !f, slashDismissed { slashDismissed = false }
            onFocus?(f)
        }
        .onDisappear { if focused { onFocus?(false) } } // gone with the keyboard (a subagent opened, another pane)
        .modifier(CompactionTracking(key: key))
        // A quote (#1058) or Message Persona (#17789) asks for the keyboard. Taken once this chat is in front and the app
        // is active: from a cold launch the field may be laid out before it can be first responder, so it tries briefly.
        .tabActiveTask(id: model.composerFocus == key) {
            guard model.composerFocus == key else { return }
            for _ in 0..<10 {
                focused = true
                try? await Task.sleep(for: .milliseconds(150))
                if focused || Task.isCancelled { break }
            }
            if model.composerFocus == key { model.composerFocus = nil }
        }
        #if DEBUG
        .task { // `-showClearConfirm YES`: the /clear confirmation, for screenshots
            guard UserDefaults.standard.bool(forKey: "showClearConfirm") else { return }
            try? await Task.sleep(for: .seconds(4))
            for _ in 0..<20 where !canClear { try? await Task.sleep(for: .seconds(1)) } // the session list loads
            confirmClear = canClear
        }
        #endif
        .stackSegment()
    }

    @inline(never) private func applyComposerDialogsAndPickers(_ base: AnyView) -> AnyView {
        base
        .accessibleConfirmationDialog("Clear Context?", isPresented: $confirmClear, titleVisibility: .visible) {
            Button("Clear [Chat View 1ef3de]", role: .destructive) {
                clearing = true
                Task {
                    let next = await model.clearContext(key)
                    clearing = false
                    if let next { onCleared?(next) }
                }
            }
        } message: {
            Text("\(model.session(key)?.agentLabel ?? "Claude") will start a new session. This chat stays in your history, and the page moves to the new session.")
        }
        .accessibleConfirmationDialog("Clear Context?", isPresented: $confirmMainClear, titleVisibility: .visible) {
            Button("Clear", role: .destructive) { Task { await performMainClear() } }
        } message: {
            Text("The current main chat will be archived with any running reply, waiting card, or unsent attachment. You can open it from the next notice.")
        }
        .accessibleConfirmationDialog("Attachments can't be sent straight to a task yet.", isPresented: Binding(
            get: { routeAttachment != nil },
            set: { if !$0 { routeAttachment = nil } }
        ), titleVisibility: .visible) {
            Button("Send to Persona") {
                guard let pending = routeAttachment else { return }
                routeAttachment = nil
                TasksStore.shared.routes[pending.conversation] = nil
                Task { _ = await sendText(pending.raw) }
            }
            Button("Open Chat") {
                guard let pending = routeAttachment else { return }
                routeAttachment = nil
                TasksStore.shared.detailTask = pending.todoID
            }
        } message: {
            Text("Send through Persona to forward, or open the task chat and attach them there.")
        }
        // the hub's pictures without the session's agent: reading the session here would redraw the box on every row
        // update (P5); past them a pick goes as a file anyway
        .mediaPicker(isPresented: $showPhotos, selection: $picks, limit: model.imageLimits(key.group).perMessage + VideoAttachments.most)
        #if os(iOS)
        .modifier(attachHost)
        .onChange(of: attachPanel.shown) { _, shown in
            floatingController?.isAttachPresented = shown
        }
        .task(id: floatingController?.pendingFocusRequest) {
            guard let id = floatingController?.pendingFocusRequest,
                  floatingController?.takeFocus(id) == true else { return }
            for _ in 0..<8 {
                focused = true
                try? await Task.sleep(for: .milliseconds(60))
                if focused || Task.isCancelled { break }
            }
        }
        .task(id: floatingController?.pendingAttachRequest) {
            guard let id = floatingController?.pendingAttachRequest,
                  floatingController?.takeAttach(id) == true else { return }
            try? await Task.sleep(for: .milliseconds(60))
            guard !Task.isCancelled else { return }
            if let opener = attachOpener {
                opener(.zero)
            } else {
                showPhotos = true
            }
        }
        .onChange(of: mentionToken != nil) { _, open in
            if !open { mentionFilter = nil }
        }
        .task { if attachOpener != nil { AttachLibrary.prewarm() } }
        .sheet(item: $contextPick) { kind in
            ContextPickerSheet(kind: kind) { ref in
                if !contexts.wrappedValue.contains(where: { $0.title == ref.title && $0.text == ref.text }) { contexts.wrappedValue.append(ref) }
            }
        }
        #endif
        .fileUploadPicker(isPresented: $showFiles) { urls in
            files.start(urls, machine: key.machineRef, model: model, dest: uploadDest)
        }
        .stackSegment()
    }

    @inline(never) private func applyComposerSheetsAndSync(_ base: AnyView) -> AnyView {
        base
        #if DEBUG
        .task { // `-openUploadDemo <name>[,<name>…]`: made-up files uploading (24 MB, then other sizes), for screenshots
            if let list = UserDefaults.standard.string(forKey: "openUploadDemo") {
                try? await Task.sleep(for: .seconds(3))
                let megabytes = [24, 2, 9, 1, 18, 5, 3, 40]
                let urls = list.split(separator: ",").enumerated().compactMap { pair -> URL? in
                    let (i, name) = pair
                    let dir = FileManager.default.temporaryDirectory.appending(path: "upload-demo/" + UUID().uuidString)
                    let url = dir.appending(path: String(name))
                    guard (try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)) != nil,
                          (try? Data(count: megabytes[i % megabytes.count] << 20).write(to: url)) != nil else { return nil }
                    return url
                }
                files.start(urls, machine: key.machineRef, model: model, dest: uploadDest, owned: true)
            }
        }
        #endif
        .modifier(ComposerCaptureSheets(camera: $showCamera, module: $moduleSheet, scan: $showScan, pages: { addScan($0) }) { add($0) })
        .sheet(isPresented: $typingModel) { SessionTypedModelSheet(key: key, session: model.session(key)) }
        #if canImport(PersonaAgentSwitch)
        .sheet(isPresented: $showSwitchAgent) { AgentEngineSwitchSheet(key: key) }
        #endif
        // `/permissions` (#6513): the pick goes through the page once the sheet is gone, where its confirmation can show.
        .sheet(isPresented: $showPermissions, onDismiss: {
            guard let mode = permissionsPick else { return }
            permissionsPick = nil
            pickMode?(mode)
        }) {
            PermissionModeSheet(key: key) { permissionsPick = $0 }
        }
        // Keep the effective conversation model fresh so the composer title matches what the next message runs (#6542):
        // re-read when the conversation changes or Model/Assistant settings change. A transcript rev would cancel this
        // request every streaming tick, so the AppModel invalidates the cache from assistant snapshots instead.
        .task(id: assistantModelTaskID()) {
            await refreshAssistantModels()
        }
        .onChange(of: picks) { _, items in
            guard !items.isEmpty else { return }
            Task { await load(items) }
        }
        .onChange(of: model.composerInbox[key]?.count ?? 0, initial: true) { _, n in
            guard n > 0, let incoming = model.composerInbox[key] else { return }
            model.composerInbox[key] = nil
            for img in incoming { add(img) }
            if !covered { focused = true }
        }
        .stackSegment()
    }

    /// The iPhone's 「+」 opens the panel (iPad and Vision Pro keep the menu); the keyboard goes down as the sheet comes up.
    private var attachOpener: ((CGRect) -> Void)? {
        #if os(iOS)
        attachPanel.opener(focused: Binding(get: { focused }, set: { focused = $0 }))
        #else
        nil
        #endif
    }

    #if os(iOS)
    private var attachHost: AttachSheetHost {
        // past the hub's pictures a pick goes as a file (`add`), so the panel takes as many as the files have room for too
        AttachSheetHost(panel: attachPanel, makeCaption: { textBinding },
                        photoRoom: model.imageLimits(key.group).roomLeft(holding: images.count) + max(0, FileAttachments.most - files.items.count),
                        videoRoom: max(0, VideoAttachments.most - videos.items.count),
                        camera: CameraPicker.isAvailable ? { showCamera = true } : nil,
                        scan: DocumentScanner.isAvailable ? { showScan = true } : nil,
                        files: { showFiles = true }, placement: composerPlacement, allPhotos: { showPhotos = true },
                        reference: { action in
                            switch action {
                            case .pick(let kind): contextPick = kind
                            default: reference(action)
                            }
                        },
                        finish: attachFinished)
    }

    /// The attachment menu on iPhone (touch and hold) and on iPad (tap).
    private var attachMenuSections: [AttachMenuSection] {
        var sections = AttachMenuSection.common(camera: CameraPicker.isAvailable ? { showCamera = true } : nil,
                                                scan: DocumentScanner.isAvailable ? { showScan = true } : nil,
                                                modules: Modules.registry.composerActions, open: { moduleSheet = $0 },
                                                placement: composerPlacement, mention: reference, context: { contextPick = $0 })
        if let prompts = AttachMenuSection.prompts(declarations.prompts, placement: composerPlacement, fill: { prompt in
            text = ExtensionTextContributions.filling(prompt)
            selection = TextSelection(insertionPoint: text.endIndex)
            focused = true
        }) {
            sections.append(prompts)
        }
        return sections
    }

    /// What the panel handed back: picked photos and videos into the composer (and sent, from its Send), or a row's action.
    private func attachFinished(_ outcome: AttachOutcome) {
        switch outcome {
        case .then(let picks, let action):
            Task { await addPicked(picks) }
            action()
        case .closed(let picks):
            Task { await addPicked(picks) }
        case .send(let picks):
            Task {
                await addPicked(picks)
                if startDirectionClear(text) { return }
                // As the box's Send: /clear first, then the gate; videos still on their way hold the message and say so (sendText).
                if offersMainClear, MainClearCommand.isCommand(text, attachments: ridingAlong) {
                    await runMainClear()
                } else if let gate { gate.action() } else if allowsSend { await sendText(text) }
            }
        }
    }

    private func addPicked(_ picks: AttachPicks) async {
        await held.addPicked(picks, machine: key.machineRef, model: model, limits: limits, dest: uploadDest)
    }
    #endif

    /// Send, unless the draft is the main conversation's `/clear`, which clears even while a turn runs and past a send gate.
    private func deliverOrGate() {
        if startDirectionClear(text) { return }
        if offersMainClear, MainClearCommand.isCommand(text, attachments: ridingAlong) {
            Task { await runMainClear() }
            return
        }
        if let gate { gate.action() } else {
            let raw = text
            Task { await sendText(raw) }
        }
    }

    private func clearSentDraft(ifMatching raw: String) {
        guard text == raw else { return }
        selection = nil
        text = ""
    }

    @discardableResult
    private func sendText(_ raw: String, draftClearedByBar: Bool = false) async -> Bool {
        if startDirectionClear(raw) { return true }
        // `/permissions` typed and sent opens the mode list, as picking it does; nothing goes to the agent (#6513). With
        // anything attached it is a message (#7996 review).
        if SessionModes.opensPermissions(raw, offered: canPickPermissions, attached: hasAttachments) {
            if !draftClearedByBar { clearSentDraft(ifMatching: raw) }
            showPermissions = true
            return true
        }
        if offersMainClear, MainClearCommand.isCommand(raw, attachments: ridingAlong) {
            if model.mainClearNeedsConfirmation() {
                confirmMainClear = true
                return false
            }
            let restoring = raw
            selection = nil
            text = ""
            let ok = await model.clearMainContext()
            if !ok, model.restoreUnsentDraft(restoring, for: key) { selection = nil }
            return ok
        }
        #if os(iOS)
        guard model.allowSendOrAutoResume(key) else { return false }
        #else
        guard model.allowSend(key) else { return false }
        #endif
        if held.busy { holdForUploads(); return false }
        let snapshot = model.captureComposerSendSnapshot(for: key, rawText: raw, draftClearedBeforeSend: draftClearedByBar)
        let t = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        let ctx = snapshot.contexts
        let comments = snapshot.comments
        let files = snapshot.attachedFiles
        let images = snapshot.images
        guard !t.isEmpty || !images.isEmpty || !files.isEmpty || !ctx.isEmpty || !comments.isEmpty else { return false }
        // Picked page excerpts ride along as <persona-context> tags before what was typed, comments as `> ` blocks
        // after them (the web's order), videos and files as <persona-file> after the text, which stays as typed (#8361).
        // Comments alone need no words.
        let alone = t.isEmpty && images.isEmpty && files.isEmpty && !comments.isEmpty
        // A forward with no note (#3807) says so, rather than pointing at "the context".
        let forwards = ctx.filter(\.isForward).count
        let lone = forwards > 1 ? String(localized: "Please look at the forwarded messages above.")
            : forwards == 1 ? String(localized: "Please look at the forwarded message above.") : String(localized: "See the context above.")
        let typed = alone ? "" : t.isEmpty ? (images.isEmpty ? (files.isEmpty ? lone : AttachedFile.standIn(files)) : String(localized: "Please look at the image [Assistant View 5ad878]")) : t
        let body = MessageComments.message(comments, text: AttachedFile.message(typed, files: files))
        let message = ContextRef.message(ctx, body: body)
        if let todoID = TasksStore.shared.routes[key.sessionID],
           let todo = TasksStore.shared.todos[todoID],
           RouteAttachmentGuard.needsChoice(hasRoute: true, attachments: images.count + files.count) {
            routeAttachment = RouteAttachmentPrompt(conversation: key.sessionID, todoID: todoID, title: todo.title, raw: raw)
            return false
        }
        // A skill picked for Persona (#6171) never goes straight to a task: the task's Agent would not take it, and the
        // words and picks would be gone with the send (the web's `skills_route`). Nothing goes; Send says why.
        if images.isEmpty, files.isEmpty, key.group == (model.hub?.group ?? ""), let todoID = TasksStore.shared.routes[key.sessionID],
           ContextRef.carriesSkill(message) {
            if let todo = TasksStore.shared.todos[todoID] {
                model.toast = Toast(ContextRef.skillRouteNotice(task: todo.title), style: .error)
                return false
            }
            // A route whose task is gone draws no chip to take it back: the message goes to Persona, as the box shows.
            TasksStore.shared.routes[key.sessionID] = nil
        }
        // Routed to a task ("Tell “xx”"): straight to its agent, not to Persona (docs/assistant/unified-entry.md「Routing」).
        // Not with videos: they are on this conversation's machine, the task's agent may be on another.
        if model.session(key)?.canSend == true, images.isEmpty, files.isEmpty, key.group == (model.hub?.group ?? ""), TasksStore.shared.sendRouted(key.sessionID, text: message) {
            if model.consumeSentComposerSnapshot(snapshot, for: key) { selection = nil }
            return true
        }
        // On screen at once; the request runs in the background (a failure turns the bubble into "Resend").
        // For an eligible stopped Agent on iOS, transparently resume it first and preserve the draft on failure (#40706).
        #if os(iOS)
        let targetKey: SessionKey
        switch await model.sendWithAutoResumeIfNeeded(key, text: message, images: snapshot.imagePayloads, isOwnerComposer: true) {
        case .sent(let destination):
            targetKey = destination
        case .resumeInFlight, .failed:
            return false
        }
        #else
        guard model.sendNow(key, text: message, images: snapshot.imagePayloads, isOwnerComposer: true) else { return false }
        let targetKey = key
        #endif
        if model.consumeSentComposerSnapshot(snapshot, for: key) { selection = nil }
        #if os(iOS)
        if text.isEmpty, key == model.assistantMain { replySpeechContext?.sentDraft() }
        #endif
        if targetKey != key { onOpenSession?(targetKey) }
        return true
    }

    /// A send while a video or a file is still on its way: nothing goes; what was typed goes back in the box (the
    /// prompt bar clears it right after asking to send).
    private func holdForUploads(restoring raw: String? = nil) {
        model.toast = Toast(held.waitNote)
        if let raw { Task { if model.restoreUnsentDraft(raw, for: key) { selection = nil } } }
    }


    private func load(_ items: [PhotosPickerItem]) async {
        let movies = items.filter(PickedMovie.isVideo) // sent as files (VideoAttach.swift)
        if !movies.isEmpty { videos.start(movies, machine: key.machineRef, model: model) }
        let currentLimits = limits
        await MessagePhotos.loadEncoded(items.filter { !PickedMovie.isVideo($0) }, maxSide: CGFloat(currentLimits.maxSide), model: model) { original, encoded in
            MessagePhotos.addPreencoded(encoded, original: original, to: &images, model: model, limits: currentLimits,
                                        spill: MessagePhotos.spill(into: files, machine: key.machineRef, model: model, dest: uploadDest))
        }
        picks = []
    }

    /// The pictures a message to this session may carry (the hub's, by its agent, #12973). Read in actions only: in `body`
    /// the session's row would redraw the box on every update (P5), so the panel and the picker take the hub's by group.
    private var limits: ImageLimits { model.imageLimits(key) }

    private func add(_ img: UIImage) {
        let currentLimits = limits
        let targetHeld = held
        let targetFiles = files
        let machineRef = key.machineRef
        let currentDest = uploadDest
        let appModel = model
        Task { @MainActor in
            guard let encoded = await MessagePhotos.encodeAsync(img, maxSide: CGFloat(currentLimits.maxSide)) else { return }
            MessagePhotos.addPreencoded(encoded, original: img, to: &targetHeld.images, model: appModel, limits: currentLimits,
                                        spill: MessagePhotos.spill(into: targetFiles, machine: machineRef, model: appModel, dest: currentDest))
        }
    }

    /// A scan's pages: the next message's photos while they fit, else one PDF uploaded as a picked file is (#3720).
    private func addScan(_ pages: [UIImage]) {
        #if os(iOS)
        // A PDF goes as the panel's Files do: a card above the box (the app's own copy, deleted once it is there).
        DocumentScanner.deliver(pages, room: limits.roomLeft(holding: images.count), model: model, add: { add($0) }) { urls in
            files.start(urls, machine: key.machineRef, model: model, dest: uploadDest, owned: true)
        }
        #endif
    }
}

#if os(iOS)
private struct PinnedSavedPromptRow: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let fill: (String, Int) -> Void

    var body: some View {
        let store = SavedPromptStore.shared
        if let projection = store.placements.projection, store.matchesDraft(key, model: model) {
            let prompts = SavedPromptPlacement.pinned(in: projection, library: store.prompts)
            let epoch = store.epoch
            if !prompts.isEmpty {
                ScrollView(.horizontal) {
                    LazyHStack(spacing: Theme.Space.s) {
                        ForEach(prompts) { prompt in
                            Button { fill(prompt.id, epoch) } label: {
                                Chip(text: prompt.name, symbol: Theme.Icon.insert, shrinks: true)
                                    .scaledFrame(maxWidth: Theme.Size.box240)
                                    .tapTargetHeight()
                                    .contentShape(.rect)
                            }
                            .buttonStyle(.plain)
                            .accessibilityHint("Fills the input box.")
                            .accessibilityIdentifier("pinned-saved-prompt-\(prompt.id)")
                        }
                    }
                    .padding(.horizontal, Theme.Space.m)
                }
                .scrollIndicators(.hidden)
                .scaledFrame(height: Theme.Size.tapTarget)
            }
        }
    }
}
#endif

#if os(iOS)
/// The starter supplies its existing bindings and catalog. The conversation tools host owns the
/// preview, placement and capability checks, including another check before applying a selection.
struct StarterPhoneEffort: ViewModifier {
    let modes: StarterComposer.ShellModes
    let starter: AssistantStarterModels
    let disabled: Bool
    let gated: Bool
    let source: @MainActor () -> String
    @Environment(AppModel.self) private var model
    @Environment(\.phoneChatComposer) private var phone
    @Environment(\.composerPlacement) private var placement

    private var available: Bool {
        guard phone, !disabled, !gated, !modes.health, ComposerModelVariant(in: placement) != .compact,
              (placement?.deviceVisibility(of: ComposerActionPlacement.model.id) ?? .pinned) == .pinned,
              let effective = StarterModesMenu.effective(modes: modes, mainDefault: starter.mainDefault, model: model),
              let list = starter.lists[effective.launcher] else { return false }
        return list.effortRule != "none" && list.locked == nil
    }

    @inline(never) private func phoneEffort() -> PhoneEffortChoice? {
        guard available else { return nil }
        let owner = source()
        let options = starter.options(for: owner)
        guard options.count > 1 else { return nil }
        let selected = modes.effort
        // Inherit the launcher's choice, exactly as in the regular starter menu.
        let inherit = SessionModes.Option(id: "", title: String(localized: "Use Launcher's"), detail: "", symbol: Theme.Icon.effortAuto)
        return PhoneEffortChoice(owner: owner, options: [inherit] + options, selected: selected) { id in
            guard available, source() == owner, selected == modes.effort, starter.options(for: owner) == options,
                  id != selected, id.isEmpty || options.contains(where: { $0.id == id }) else { return }
            modes.effort = id
        }
    }

    func body(content: Content) -> some View {
        content.environment(\.phoneEffortChoice, phoneEffort())
    }
}

nonisolated private struct PhoneEffortSource: Hashable, Sendable {
    let key: SessionKey
    let scope: String
    let machine: MachineRef
    let manager: String?
    let revision: Int
    let launcher: String
    let model: String
    let selected: String
    let levels: [String]?

    /// The session can advertise its own ordered list. Otherwise use the same scoped catalog as the model sheet.
    /// Never use the generic effort menu's compatibility fallback to infer a particular model's capabilities.
    @MainActor func options(in app: AppModel) async -> [SessionModes.Option] {
        if let levels { return levels.compactMap { SessionModes.effort($0) } }
        guard !launcher.isEmpty, !Task.isCancelled, let api = app.api(key.group)?.manager(manager),
              let list = try? await api.launcherModels(machine: machine.id, launcher: launcher, refresh: false, purpose: "assistant"),
              !Task.isCancelled, list.effortRule != "none", list.locked == nil else { return [] }
        let aliases = AssistantModelChoice.selectionAliases(list)
        guard let row = aliases[model.lowercased()],
              let entry = list.models.first(where: { row.isEmpty ? $0.isDefault : $0.id == row }),
              !entry.custom, let choices = entry.selectableEfforts else { return [] }
        return choices.compactMap { SessionModes.effort($0) }
    }
}

private struct PhoneEffortMenu: ViewModifier {
    let source: PhoneEffortSource?
    let apply: (PhoneEffortSource, String) -> Void
    @Environment(AppModel.self) private var model
    @Environment(\.composerPlacement) private var placement
    @State private var resolved: PhoneEffortSource?
    @State private var options: [SessionModes.Option] = []

    private var choice: PhoneEffortChoice? {
        guard let source, source == resolved else { return nil }
        return PhoneEffortChoice(owner: source.key.sessionID, options: options, selected: source.selected) { id in
            guard resolved == source, options.contains(where: { $0.id == id }) else { return }
            apply(source, id)
        }
    }

    func body(content: Content) -> some View {
        let offered = source != nil && ComposerModelVariant(in: placement) != .compact
            && (placement?.deviceVisibility(of: ComposerActionPlacement.model.id) ?? .pinned) == .pinned
        content.environment(\.phoneEffortChoice, offered ? choice : nil)
            .tabActiveTask(id: offered ? source : nil) {
                guard offered, let source else {
                    if resolved != nil { resolved = nil }
                    return
                }
                let rows = await source.options(in: model)
                guard !Task.isCancelled else { return }
                options = rows
                resolved = source
            }
    }
}
#endif

/// Bridges `ComposerDraftState` and `ComposerSelectionBox` into `ShellComposerBar` inside a child body.
/// `SwiftUI.Binding.init(get:set:)` eagerly invokes `get()`, so creating the bindings here keeps outer
/// `Composer.body` (banners, readiness cards, menus, sheets) completely unsubscribed from per-keystroke
/// draft and selection updates (#32101).
private struct ComposerShellHost<Attach: View, Modes: View & Equatable, Top: View>: View {
    let draft: ComposerDraftState
    let selectionBox: ComposerSelectionBox
    let writeDraft: (String) -> Void
    var placeholder: String
    var showsFieldHoldPrompt: Bool
    #if os(iOS)
    var focused: Binding<Bool>
    #else
    var focused: FocusState<Bool>.Binding
    #endif
    var canSend: Bool
    var hasAttachments: Bool
    var stop: (() -> Void)?
    var voice: (() -> Void)?
    var voiceLabel: String?
    var modesTitle: SessionModes.ComposerTitle?
    var modesDisclosure: Bool
    var quotes: Binding<[ContextRef]>?
    var gate: SendGate?
    var openAttach: ((CGRect) -> Void)?
    var glows: Bool
    var dictationHints: () -> [String]
    var dictationRequest: DictationRequest? = nil
    var takeDictation: ((DictationRequest) -> Bool)? = nil
    var onDictationActiveChange: ((Bool) -> Void)? = nil
    var pasteImage: ((UIImage) -> Void)?
    var send: () -> Void
    @ViewBuilder var attach: () -> Attach
    var modes: () -> Modes
    @ViewBuilder var top: () -> Top

    var body: some View {
        let textBinding = Binding(get: { draft.text }, set: writeDraft)
        let selectionBinding = Binding(get: { selectionBox.selection }, set: { selectionBox.selection = $0 })
        ShellComposerBar(
            placeholder: placeholder,
            showsFieldHoldPrompt: showsFieldHoldPrompt,
            text: textBinding,
            selection: selectionBinding,
            focused: focused,
            canSend: canSend,
            hasAttachments: hasAttachments,
            stop: stop,
            voice: voice,
            voiceLabel: voiceLabel,
            modesTitle: modesTitle,
            modesDisclosure: modesDisclosure,
            quotes: quotes,
            gate: gate,
            openAttach: openAttach,
            glows: glows,
            dictationHints: dictationHints,
            dictationRequest: dictationRequest,
            takeDictation: takeDictation,
            onDictationActiveChange: onDictationActiveChange,
            pasteImage: pasteImage,
            send: send,
            attach: attach,
            modes: modes,
            top: top
        )
    }
}

/// Keeps live cursor selection outside `Composer`'s view state so keystroke caret updates do not
/// re-evaluate outer composer chrome unless `@` mention detection is active (#32101).
@MainActor @Observable final class ComposerSelectionBox {
    var selection: TextSelection?
}

/// Reads the live draft text for `/loop` hints only while `ComposerDraftState.isLoopDraft` is true (#32101).
private struct ComposerLoopDraftHint: View {
    let draft: ComposerDraftState

    var body: some View {
        if let hint = LoopCommand.hint(draft.text) {
            LoopDraftNote(hint: hint)
                .transition(.opacity)
        }
    }
}

/// Observes only empty <-> non-empty draft transitions for a single conversation (#32101).
struct DraftEmptyWatcher: View {
    let key: SessionKey
    var onChange: (Bool) -> Void
    @Environment(AppModel.self) private var model

    var body: some View {
        let empty = model.draftState(key).isEmpty
        Color.clear.onChange(of: empty) { _, isEmpty in onChange(isEmpty) }
    }
}

/// The composer's draft, read in a body of its own: the footer around it (cards, dock, the composer's own view) is not
/// drawn again for every keystroke. Uses the per-conversation `ComposerDraftState` cell so typing in another chat
/// never invalidates this reader (#32101).
struct DraftReader<Content: View>: View {
    let key: SessionKey
    @ViewBuilder var content: (String) -> Content
    @Environment(AppModel.self) private var model

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("DraftReader")
        #endif
        content(model.draftState(key).text)
    }
}

/// Isolates `@Environment(\.scenePhase)` observation from `Composer.body` so scene-phase transitions (Notification
/// Center, Control Center, backgrounding) never redraw the entire composer tree (P5, #48751).
private struct ComposerScenePhaseDriver: View {
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase
    let key: SessionKey
    let declarations: ExtensionTextContributions
    let ultracodeOffered: Bool
    let voiceOffered: () -> Bool
    let startVoice: () -> Void

    var body: some View {
        let isActive = phase == .active
        Color.clear
            .frame(width: Theme.Space.flush, height: Theme.Space.flush)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
            // The Claude quota beside ultracode's switch (#1307): kept no older than two minutes while the chat offers the
            // switch and is in front, so a menu opened after a long stay in the chat says where the quota is now.
            .tabActiveTask(id: ultracodeOffered && isActive) {
                guard ultracodeOffered, isActive else { return }
                await UsageWindowsStore.shared.keepFresh(model)
            }
            .tabActiveTask(id: ExtensionTextSource(
                group: key.group,
                features: model.features(key.group),
                hub: model.api(key.group)?.config.url.absoluteString,
                active: isActive
            )) {
                guard isActive else { return }
                await declarations.refreshWhileActive(api: model.api(key.group))
            }
            // Voice (docs/assistant/voice.md 6.1): asks the hub about it, says why there is none, and the DEBUG switches (6.8).
            .background {
                model.voice?.composerSupport(
                    key: key,
                    active: isActive,
                    offered: voiceOffered,
                    start: startVoice
                )
            }
    }
}
