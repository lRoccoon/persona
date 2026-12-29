import PersonaKit
import PersonaWire
import SwiftUI

/// The composer's "/" menu: Claude Code's own commands, and Persona' quick messages under a short word. Picking one
/// types `text` into the draft; send sends it.
struct SlashCommand: Identifiable {
    /// The + menu's entry (the original input line).
    var title: String
    var symbol: String
    /// The "/" word and its description (the BeautifulUI style's prompt bar).
    var word: String
    var detail: String
    var text: String
    /// Picking it only drafts the text in the legacy menu (/loop).
    var drafts = false
    var maintenance = false
    var id: String { word }

    static let all: [SlashCommand] = [
        SlashCommand(title: String(localized: "Continue", comment: "Slash command title: let the agent keep going"), symbol: "forward", word: String(localized: "/continue", comment: "Slash command word the user can type"), detail: String(localized: "Let it keep going"), text: String(localized: "Continue")),
        SlashCommand(title: String(localized: "Compact Context /compact"), symbol: Theme.Icon.collapseAll, word: "/compact", detail: String(localized: "Compact context"), text: "/compact", maintenance: true),
        SlashCommand(title: String(localized: "View Context /context"), symbol: "chart.pie", word: "/context", detail: String(localized: "View context"), text: "/context", maintenance: true),
        SlashCommand(title: String(localized: "Commit and Push"), symbol: "arrow.up.doc", word: String(localized: "/commit", comment: "Slash command word the user can type"), detail: String(localized: "Commit by the conventions and push"), text: String(localized: "Commit the current changes following the conventions and push them", comment: "Message sent to the agent when the command is picked")),
        SlashCommand(title: String(localized: "Report Progress"), symbol: Theme.Icon.list, word: String(localized: "/report", comment: "Slash command word the user can type"), detail: String(localized: "Report progress and what's left"), text: String(localized: "Briefly report your progress so far and what's left", comment: "Message sent to the agent when the command is picked")),
    ]

    /// Claude Code's /loop (#2601): `/loop [interval] <what to do>` re-runs the prompt on a schedule.
    static let loop = SlashCommand(title: String(localized: "Repeat on a schedule /loop"), symbol: Theme.Icon.inProgress, word: "/loop", detail: String(localized: "Repeat a task on a schedule"),
                                   text: LoopCommand.text, drafts: true)

    /// What a session's composer offers: /loop only to Claude agents (`LoopCommand.offered`).
    static func commands(loop: Bool, includeMaintenance: Bool = true) -> [SlashCommand] {
        let commands = includeMaintenance ? all : all.filter { !$0.maintenance }
        return loop ? commands + [Self.loop] : commands
    }
}

/// Over the composer while the draft is a /loop command: what it will repeat and how often, or what it still lacks
/// (the web's line under its box, #1586).
struct LoopDraftNote: View {
    var hint: LoopHint

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.inProgress).font(Theme.Font.labelStrong)
                .foregroundStyle(hint.missing ? AnyShapeStyle(.tertiary) : AnyShapeStyle(Theme.loop))
            Text(hint.text).font(Theme.Font.secondary)
                .foregroundStyle(hint.missing ? AnyShapeStyle(.tertiary) : AnyShapeStyle(.secondary))
                .lineLimit(2)
            Spacer(minLength: 0)
        }
        .padding(.horizontal, Theme.Space.m)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("chat.loopHint")
    }
}

/// A row of the list typing "/" opens over the composer, as the web's (`AGENT_COMMANDS` in web/src/views/shell/chat/Composer.tsx):
/// the word, what it does and, for a quick message, the words it puts in the box. The BeautifulUI prompt bar has its own.
struct SlashMenuRow: Identifiable, Equatable {
    var word: String
    var detail: String
    var text: String
    /// A saved prompt's id (#9436): its row may share a word with a command of the chat's, and stays a row of its own.
    var savedID: String? = nil
    /// A skill of the chat's (#6171): picking it puts the skill over the box (`ContextRef.skill`), typing nothing. It
    /// may share a word with a command or a saved prompt and stays a row of its own.
    var skill: CLISkill? = nil
    var id: String { skill.map { "skill:\($0.id)" } ?? savedID.map { "saved:\($0)" } ?? word }

    /// A saved prompt as a row (docs/apple/ios.md "Saved prompts"): its name after "/", **Saved** as where it comes from,
    /// and its text, which picking it types into the box.
    static func saved(_ p: SavedPrompt) -> SlashMenuRow {
        SlashMenuRow(word: "/" + p.name, detail: savedDetail, text: p.text, savedID: p.id)
    }

    /// A skill as a row: its name after "/", **Skill** as where it comes from, and what it does at the row's end.
    static func skill(_ s: CLISkill) -> SlashMenuRow {
        SlashMenuRow(word: "/" + s.name, detail: skillDetail, text: "", skill: s)
    }

    /// A saved prompt's row says where it comes from (#9436), in both "/" lists.
    static let savedDetail = String(localized: "Saved [Slash Menu 9436a1]", comment: "Slash list: where a row comes from, the user's saved prompts")
    static let skillDetail = String(localized: "Skill [Slash Menu 6171]", comment: "Slash list: where a row comes from, the skills this chat can use")

    /// What a quick message sends, or what a skill does, shown at the row's end; a command is its own text.
    var preview: String? {
        if let skill { return skill.description.flatMap { $0.isEmpty ? nil : $0 } }
        return text.hasPrefix("/") ? nil : text
    }

    static let model = SlashMenuRow(word: "/model", detail: String(localized: "Switch model"), text: "/model ")
    /// Persona's own (#6513, the web's #6476): opens the permission mode list instead of going to the agent.
    static let permissions = SlashMenuRow(word: SessionModes.permissionsCommand, detail: String(localized: "Switch permission mode"), text: SessionModes.permissionsCommand)
    static let clear = SlashMenuRow(word: "/clear", detail: String(localized: "Clear the chat and start over"), text: "/clear")
    static let directionClear = SlashMenuRow(word: "/clear", detail: String(localized: "Start fresh in this direction"), text: "/clear")
    /// Picked from this list the draft is only the "/word" typed so far, so the row's text replaces it as any row's does.
    static let loop = SlashMenuRow(word: SlashCommand.loop.word, detail: SlashCommand.loop.detail, text: SlashCommand.loop.text)

    /// The web's order: its quick messages, then Claude Code's commands. A quick command added later goes after these.
    /// The words as `SlashCommand.all` has them (localized), so the order holds in every language.
    private static let order = [String(localized: "/continue", comment: "Slash command word the user can type"),
                                String(localized: "/commit", comment: "Slash command word the user can type"),
                                String(localized: "/report", comment: "Slash command word the user can type"), "/compact", "/context"]

    /// The rows an agent's chat offers: /model where the phone can pick one, /permissions where its mode can be switched
    /// (`SessionModes.offersPermissionsCommand`), /loop for a Claude agent (`LoopCommand.offered`), /clear where the pane
    /// takes it.
    static func rows(model: Bool, permissions: Bool = false, loop: Bool = false, clear: Bool,
                     includeMaintenance: Bool = true) -> [SlashMenuRow] {
        let quick = SlashCommand.commands(loop: false, includeMaintenance: includeMaintenance)
            .sorted { (order.firstIndex(of: $0.word) ?? order.count) < (order.firstIndex(of: $1.word) ?? order.count) }
        var out = quick.map { SlashMenuRow(word: $0.word, detail: $0.detail, text: $0.text) }
        if model, includeMaintenance { out.append(.model) }
        if permissions { out.append(.permissions) }
        if loop { out.append(.loop) }
        if clear { out.append(.clear) }
        return out
    }

    /// The composer's "/" list. The main conversation adds `/clear` to the rows it already had (#5100);
    /// an agent's own `/clear` stays where `rows` put it. The prompt bar does not use this list (`showsList` false).
    /// `saved`: the current assistant's saved prompts (#9436), after the chat's own commands, in their list's order; a chat
    /// with no commands of its own (`showsList` false) still lists them, as the web does.
    static func slashRows(draft: String, picked: String?, showsList: Bool, model: Bool, permissions: Bool = false, loop: Bool,
                          agentClear: Bool, mainClear: Bool, saved: [SavedPrompt] = [], includeMaintenance: Bool = true) -> [SlashMenuRow] {
        guard showsList || !saved.isEmpty, draft.hasPrefix("/"), draft != picked else { return [] }
        var listed = showsList
            ? rows(model: model, permissions: permissions, loop: loop, clear: agentClear && !mainClear, includeMaintenance: includeMaintenance)
            : []
        if showsList, mainClear, !listed.contains(where: { $0.word == Self.clear.word }) { listed.append(.clear) }
        listed += saved.map(Self.saved)
        return matching(draft, in: listed)
    }

    /// The rows for a draft: one word after a "/" at the start, matched at the start of the command or anywhere in its
    /// description; nothing for any other draft.
    static func matching(_ draft: String, in rows: [SlashMenuRow]) -> [SlashMenuRow] {
        guard let query = query(draft) else { return [] }
        guard !query.isEmpty else { return rows }
        let q = query.lowercased()
        return rows.filter { $0.word.dropFirst().lowercased().hasPrefix(q) || $0.detail.contains(q) }
    }

    /// The word after the "/" while the draft is one, and the list may be up: "" for "/" alone; nil for anything else
    /// ("/path more words", a draft that does not start with "/") or the very draft a row was picked into.
    static func query(_ draft: String, picked: String? = nil) -> String? {
        guard draft.hasPrefix("/"), !draft.contains(where: \.isWhitespace), draft != picked else { return nil }
        return String(draft.dropFirst())
    }
}

/// What the "/" list shows: its rows and, while it has some to say, one quiet line under them (#6171).
struct SlashList: Equatable {
    var rows: [SlashMenuRow] = []
    var status: String? = nil

    static let closed = SlashList()
    var isEmpty: Bool { rows.isEmpty && status == nil }

    /// The skills a chat offers in its "/" list: where their read is, those that match the word, and whether "/" alone
    /// lists them (Persona's conversations and the new conversation page) or only a typed word does (an Agent's chat,
    /// whose own commands "/" alone shows first, as the web's #12535).
    struct Skills: Equatable {
        var phase: SkillPicks.Phase
        var matching: [CLISkill]
        var bare: Bool
        /// The catalog said it lists everything; an empty one that does not says none were found (`notFoundLine`).
        var complete = true
    }

    /// The chat's own rows (`base`, already matched to the word), then its skills; the quiet line says the skills are on
    /// their way, or why "/" alone lists nothing. A typed word that matches nothing closes the list as it always did, so
    /// a path or a word of the message never leaves a line over the box; one with another "/" in it (a path) never
    /// shows the loading line either. Without skills (`skills` nil: the frozen Mac, a chat that has none to offer) the
    /// list is `base`, as before.
    static func make(base: [SlashMenuRow], query: String, skills: Skills?) -> SlashList {
        guard let skills else { return SlashList(rows: base) }
        let lists = skills.bare || !query.isEmpty
        guard lists else { return SlashList(rows: base) }
        let rows = base + skills.matching.map(SlashMenuRow.skill)
        let status: String?
        switch skills.phase {
        case .idle, .loading:
            status = (rows.isEmpty || skills.matching.isEmpty) && !query.contains("/") ? loadingLine : nil
        case .failed where rows.isEmpty && query.isEmpty:
            status = failedLine
        case .ready where rows.isEmpty && query.isEmpty && !skills.complete:
            status = notFoundLine
        case _ where rows.isEmpty && query.isEmpty:
            status = noneLine
        default:
            status = nil
        }
        return SlashList(rows: rows, status: status)
    }

    static let loadingLine = String(localized: "Loading skills…", comment: "Slash list: the chat's skills are still being read")
    static let noneLine = String(localized: "No skills here", comment: "Slash list: this chat has no skills to offer")
    /// The catalog lists only what it could find (the local skill folders) and found none.
    static let notFoundLine = String(localized: "No skills found", comment: "Slash list: the chat's skill folders hold none, though the runtime may have others")
    static let failedLine = String(localized: "Couldn't load skills right now", comment: "Slash list: the chat's skills could not be read (offline, timed out)")
}

/// The "/" list over the composer: a tap puts the row's text in the box (it does not send). Past five and a half rows it
/// scrolls, the half row saying so, and it shares `MentionMenu.cap` against `mentionRoom` so overflow stays reachable and
/// unclipped above the editor (#32104). Escape (hardware or VoiceOver) and tapping the transcript dismiss it cleanly.
/// A chat's skills follow its own rows under a hairline, and `status` is the quiet line under them (#6171). Rows that
/// change while a finger is on one (skills read late) wait for it to lift, so the row under it never moves.
struct SlashMenu: View {
    var rows: [SlashMenuRow]
    var status: String? = nil
    var dismiss: (() -> Void)? = nil
    var pick: (SlashMenuRow) -> Void
    @Environment(\.mentionRoom) private var room
    /// One row's height and the list's own height as drawn (quantized to prevent layout feedback loops).
    @State private var rowHeight: CGFloat = 0
    @State private var ownHeight: CGFloat = 0
    /// A finger is on a row: what the list showed then, until it lifts.
    @State private var pressed = false
    @State private var held: SlashList?

    private var shown: SlashList { held ?? SlashList(rows: rows, status: status) }

    private var cap: CGFloat {
        MentionMenu.cap(row: rowHeight > 0 ? rowHeight : Theme.Size.tapTarget, page: room?.mentionPage ?? 0,
                        reserved: room?.mentionReserved ?? 0, footer: room?.mentionFooter ?? 0, own: ownHeight)
    }

    var body: some View {
        ScrollView {
            list
        }
        .scrollBounceBehavior(.basedOnSize)
        // As tall as its rows up to the room-aware cap: stays inside the common ancestor without clipping top rows.
        .frame(maxHeight: cap)
        .fixedSize(horizontal: false, vertical: true)
        .padding(.vertical, Theme.Space.xs)
        .surface(in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { h in
            if abs(ownHeight - h) >= 0.5 { ownHeight = h }
        }
        .onChange(of: pressed) { _, down in
            held = down ? SlashList(rows: rows, status: status) : nil
        }
        .onKeyPress(.escape) {
            guard let dismiss else { return .ignored }
            dismiss()
            return .handled
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel(String(localized: "Quick Commands [Chat View c813e6]"))
        .accessibilityAction(.escape) { dismiss?() }
        .accessibilityIdentifier("slash-menu")
    }

    private var list: some View {
        let shown = shown
        return VStack(spacing: 0) {
            VStack(spacing: 0) {
                ForEach(Array(shown.rows.enumerated()), id: \.element.id) { i, row in
                    if i > 0, row.skill != nil, shown.rows[i - 1].skill == nil {
                        Divider().padding(.horizontal, Theme.Space.m)
                    }
                    Button { pick(row) } label: {
                        HStack(spacing: Theme.Space.s) {
                            Text(row.word).font(Theme.Font.code).foregroundStyle(.primary).fixedSize()
                            Text(row.detail).font(Theme.Font.secondary).foregroundStyle(.secondary).truncationMode(.tail)
                            Spacer(minLength: Theme.Space.s)
                            if let preview = row.preview {
                                Text("「\(preview)」").font(Theme.Font.caption).foregroundStyle(.tertiary).truncationMode(.tail)
                                    .layoutPriority(-1)
                            }
                        }
                        .lineLimit(1)
                        .padding(.horizontal, Theme.Space.m)
                        .scaledFrame(minHeight: Theme.Size.tapTarget)
                        .contentShape(.rect)
                    }
                    .buttonStyle(SlashRowStyle(pressed: $pressed))
                    .accessibilityLabel(row.word)
                    .accessibilityHint(row.preview.map { "\(row.detail), \($0)" } ?? row.detail)
                    .accessibilityIdentifier(row.skill.map { "slash-menu.skill.\($0.name)" } ?? "slash-menu.\(row.word)")
                }
            }
            .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { h in
                guard !shown.rows.isEmpty else { return }
                let next = (h / CGFloat(shown.rows.count)).rounded()
                if abs(rowHeight - next) >= 0.5 { rowHeight = next }
            }
            if let status = shown.status {
                Text(status)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, Theme.Space.m)
                    .scaledFrame(minHeight: Theme.Size.tapTarget)
                    .accessibilityIdentifier("slash-menu.status")
            }
        }
    }
}

/// A "/" row dims while pressed, as a plain button does, and says when a finger is on it (`SlashMenu.held`).
private struct SlashRowStyle: ButtonStyle {
    @Binding var pressed: Bool

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .opacity(configuration.isPressed ? 0.7 : 1)
            .onChange(of: configuration.isPressed) { _, down in
                if pressed != down { pressed = down }
            }
    }
}
