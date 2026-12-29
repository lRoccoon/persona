import Foundation
import PersonaWire

// Interaction, question, resolution, and terminal screen-dialog wire models split from Models.swift.

nonisolated extension ModelsWireScope {
    struct Question: Codable, Hashable, Sendable, Identifiable {
        var question: String
        var header: String? = nil
        @DefaultFalse var multiSelect: Bool = false
        @DefaultEmpty var options: [QuestionOption] = []
        var body: String? = nil
        var bodyFormat: String? = nil
        var id: String { question }

        static func hasBody(_ body: String?) -> Bool {
            body?.unicodeScalars.contains { !$0.properties.isWhitespace } == true
        }

        enum CodingKeys: String, CodingKey {
            case question, header, options, body
            case multiSelect = "multi_select"
            case bodyFormat = "body_format"
        }
    }
}

typealias Question = ModelsWireScope.Question

nonisolated enum InteractionKind: String, Codable, Sendable {
    /// `elicitation`: an MCP server's form or link (docs/protocol/protocol.md "MCP elicitation"). The hub sends it only to an
    /// app that declared it in `client_hello` (the iOS app, `LiveConnection.helloFeatures`).
    case question, plan, permission, screen, elicitation
}

nonisolated struct QuestionOption: Codable, Hashable, Sendable {
    var label: String
    var description: String?
    /// Optional code / ASCII mockup / config preview attached to an individual option (`options[].preview`, aligned
    /// with Web `lib/option-preview.ts`).
    var preview: String?
    /// "defer" on a manager work card's put-off choices (#6753): picking one only clears the card on the hub and sends
    /// nothing to the Agent. Missing on every other option.
    var action: String?

    /// Mirrors Web `lib/option-preview.ts` (`optionPreviewText`): strips only leading/trailing blank lines (preserving
    /// first-line indentation) and removes a single enclosing Markdown fence (` ``` ` or `~~~`) only when the whole
    /// preview is one fenced block whose body does not contain the same fence marker.
    static func previewText(_ raw: String?) -> String? {
        guard let raw, !raw.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        let normalized = raw.replacingOccurrences(of: "\r\n", with: "\n")
        var text = normalized
        if let leading = text.range(of: #"^[ \t]*\n"#, options: .regularExpression) {
            text.removeSubrange(leading)
        }
        if let trailing = text.range(of: #"\n[ \t]*$"#, options: .regularExpression) {
            text.removeSubrange(trailing)
        }
        let fencePattern = #"^[ \t]*(`{3,}|~{3,})[^\n`]*\n([\s\S]*?)\n[ \t]*\1[ \t]*$"#
        if let regex = try? NSRegularExpression(pattern: fencePattern),
           let match = regex.firstMatch(in: text, range: NSRange(text.startIndex..., in: text)),
           let markerRange = Range(match.range(at: 1), in: text),
           let bodyRange = Range(match.range(at: 2), in: text) {
            let marker = String(text[markerRange])
            let body = String(text[bodyRange])
            if !body.contains(marker) {
                return body.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : body
            }
        }
        return text
    }

    /// "Take the longest one (Recommended)" → ("Take the longest one", true): the words to show and whether Claude recommends it.
    /// The answer sent back keeps the original label. Phone and watch draw 「推荐」 instead of the suffix.
    static func display(_ label: String) -> (String, Bool) {
        for suffix in [" (Recommended)", "(Recommended)", "（推荐）", "(推荐)"] where label.hasSuffix(suffix) { // i18n-ignore: matches option labels from the agent
            return (String(label.dropLast(suffix.count)).trimmingCharacters(in: .whitespaces), true)
        }
        return (label, false)
    }
}

/// A decoded optional Date that also retains its RFC3339 text for exact occurrence
/// comparisons. Assigning a Date directly clears the wire text and keeps the old
/// memberwise-initializer behavior; equality remains the old Date-only equality.
/// This is plain storage rather than a property wrapper on Interaction: Swift 6.2
/// does not allow a property wrapper on a stored property of a nonisolated type.
nonisolated struct InteractionOccurrenceDate: Codable, Hashable, Sendable {
    private var raw: String?
    var wrappedValue: Date? {
        didSet { raw = nil }
    }
    var projectedValue: String? { raw }

    init() {
        wrappedValue = nil
        raw = nil
    }

    init(wrappedValue: Date?) {
        self.wrappedValue = wrappedValue
        raw = nil
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if try container.decodeNil() {
            self.init()
            return
        }
        // Match JSON.decoder's existing date behavior, including an invalid value
        // becoming the zero Date rather than dropping the whole interaction.
        let text = (try? container.decode(String.self)) ?? ""
        self.init(wrappedValue: JSON.parseDate(text) ?? Date(timeIntervalSince1970: 0))
        raw = text.isEmpty ? nil : text
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        if let raw {
            try container.encode(raw)
        } else {
            try container.encode(wrappedValue)
        }
    }

    static func == (lhs: Self, rhs: Self) -> Bool { lhs.wrappedValue == rhs.wrappedValue }
    func hash(into hasher: inout Hasher) { hasher.combine(wrappedValue) }
}

/// Whether an answer completion may remove a pending card. A dated answer removes only the exact displayed
/// occurrence; an old timestamp-less card keeps the legacy ID-only behavior.
nonisolated func interactionRemovalMatches(_ candidate: Interaction, resolved: Interaction) -> Bool {
    guard candidate.uid == resolved.uid else { return false }
    guard let occurrence = resolved.createdAtWire else { return true }
    return candidate.createdAtWire == occurrence
}

/// The external app that takes a card's answer when Persona cannot (`Interaction.answer_in`, #41220).
/// An unrecognized value from a newer hub decodes to `.unknown(raw)` without dropping the card.
nonisolated enum AnswerApp: Hashable, Sendable {
    case orca
    case unknown(String)

    var rawValue: String {
        switch self {
        case .orca: "orca"
        case .unknown(let raw): raw
        }
    }

    init?(wire: String?) {
        guard let raw = wire?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else { return nil }
        switch raw {
        case "orca": self = .orca
        default: self = .unknown(raw)
        }
    }
}

nonisolated struct Interaction: Codable, Identifiable, Hashable, Sendable {
    var id: String
    var machineID: String
    var sessionID: String
    var sessionTitle: String?
    /// The task (docs/assistant/unified-entry.md) the asking agent works for: filled in by the phone for the watch, not sent by
    /// the hub.
    var taskTitle: String?
    var cwd: String?
    var kind: InteractionKind
    /// Display precision stays Date-compatible; `createdAtWire` retains the full occurrence timestamp.
    /// The separate box is not a CodingKey: encoding below writes it as created_at, preserving the exact input text.
    var createdAt: Date? = nil {
        didSet { createdAtOccurrence = InteractionOccurrenceDate(wrappedValue: createdAt) }
    }
    /// Internal only because a private stored property would make Interaction's memberwise initializer private.
    var createdAtOccurrence = InteractionOccurrenceDate()
    var expiresAt: Date?
    var toolName: String?
    var toolUseID: String?
    var questions: [Question]?
    var hasQuestionBody: Bool {
        kind == .question && questions?.contains { Question.hasBody($0.body) } == true
    }
    /// Whether this question's runtime can release its waiter without an answer (`cancel` on Resolution).
    var canCancel: Bool?
    /// Whether the hub can accept an answer before it reaches the Agent (#18270).
    var canQueueAnswer: Bool?
    var terminalOnly: Bool?
    /// External app that alone takes this card's answer when Persona cannot (`answer_in`, #41220).
    var answerIn: AnswerApp? = nil
    var questionSourceUnavailable: Bool?
    var answerDelivery: String?
    var plan: String?
    /// The permission mode a plan-mode start goes on in after approval (#3784). Older hubs and sessions omit it.
    var planThen: String?
    var toolInput: JSONValue?
    /// Derived from tool_input while decoding the interaction. The original JSON remains the wire representation.
    var settingsApprovalDiff: SettingsApprovalPresentation? = nil
    var summary: String?
    /// A script ask's opt-in reply-Markdown rendering; missing and unrecognized values stay literal (#10857).
    var format: String?
    var screen: String?
    /// The screen's dialog as the hub read it (newer hubs): answer with `Resolution.option`.
    var dialog: ScreenDialog?
    /// The terminal asks for a password: typed into a password field, not kept anywhere.
    var secret: Bool?
    var fields: [InteractionField]?
    /// Candidate outbound sender identities offered on outbound message permission cards.
    var senderOptions: [SenderOption]? = nil
    /// Server-chosen default sender key; empty or disabled requires an explicit user pick (Non-Auto-Promotion).
    var defaultSender: String? = nil
    /// Editable outbound message body offered on editable permission cards.
    var editableText: String? = nil
    /// Server-computed deterministic voice and fact lint report attached to an outbound approval card.
    var lintReport: VoiceLintReport? = nil
    /// Canonical LF-normalized SHA-256 digest of the server-frozen outbound draft.
    var draftSHA256: String? = nil
    /// The card's class and its secondary actions as the hub declares them (#24198, `CardActions`); absent from a hub
    /// before it, and from one in a shape this build cannot read: the app's own rules then.
    var card: PendingCard? = nil
    /// True when the card offers explicit outbound sender identities to pick from.
    var hasSenderOptions: Bool { !(senderOptions ?? []).isEmpty }
    /// True when the card carries an editable outbound message body.
    var hasEditableText: Bool { editableText != nil }
    /// True when the card carries blocking voice-lint findings requiring owner review and acknowledgement.
    var hasVoiceLintHardBlocks: Bool { !(lintReport?.hardBlocks ?? []).isEmpty }
    /// True when the card carries any voice-lint diagnostics (hard blocks, soft hints, or pre-card auto-fixes).
    var hasVoiceLintDiagnostics: Bool {
        guard let lintReport else { return false }
        return !(lintReport.hardBlocks ?? []).isEmpty
            || !(lintReport.softHints ?? []).isEmpty
            || !(lintReport.autoFixes ?? []).isEmpty
    }
    /// True when the card carries a server-frozen draft SHA-256 binding.
    var hasDraftSHA256: Bool { !(draftSHA256?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true) }
    /// True when one-tap approval must be blocked so the owner reviews in-app (sender choice, inline editing, or blocking voice-lint warnings).
    var requiresInteractiveApproval: Bool {
        kind == .permission && (hasSenderOptions || hasEditableText || hasVoiceLintHardBlocks)
    }
    /// True when the in-chat permission card should render `OutboundPermissionForm` (all interactive approval cards plus non-blocking voice-lint diagnostics or draft-hash binding).
    var usesOutboundPermissionForm: Bool {
        requiresInteractiveApproval || (kind == .permission && (hasVoiceLintDiagnostics || hasDraftSHA256))
    }
    /// Form fields or password-run inputs that route to `PermissionInputForm`.
    var requiresFieldInput: Bool { !(fields ?? []).isEmpty || isSecretRun }
    /// True when the manager requires the owner to open the complete card before quick Allow is offered
    /// (`requires_review: true` on the interaction or its generated `PendingCard`). Absent or false keeps
    /// quick-Allow paths enabled.
    var requiresFullCardReview: Bool { requiresReview == true || card?.requiresReview == true }
    /// Something to fill in or confirm before it can be allowed: every quick Allow (lists, menus, Siri, notifications,
    /// Live Activity, urgent call, and the watch) is off. The password card counts even without its field, so no path
    /// allows it without a password, and so do MCP forms/links, hand-off cards, interactive outbound approval cards, and
    /// cards marked `requires_review`.
    var requiresInput: Bool { requiresFieldInput || isSecretHandoff || kind == .elicitation || requiresInteractiveApproval || requiresFullCardReview }
    /// Who asks when it is not Claude Code: "codex" / "traex" (a card read off a Codex TUI, docs/integrations/codex.md「Questions and approvals」).
    var agent: String?
    /// Why the agent asks for this permission, in its words.
    var reason: String?
    /// What "always allow" allows for this request ("don't ask about this command again this session"); a Codex card without it offers no such button.
    var alwaysLabel: String?
    /// The persisted scope granted by this card; absent on older hubs and terminal-only sessions.
    var alwaysKeys: [String]?
    /// Whether answering Always is kept, as the manager says (#3590): false on its own cards, which keep nothing, so
    /// they offer only Allow and Deny; absent (an older hub, an Agents session's card) the card's own rule (`offersAlways`).
    var alwaysHonored: Bool?
    /// Asked only because its computer did not confirm every path this read-only command reads is in its workspace
    /// (docs/protocol/protocol.md "Read-only commands"); the card says so in one plain line. Absent on older hubs.
    var readPathsUnconfirmed: Bool?
    /// The manager's own tool by its name for people ("iPhone control" for iphone_do); absent on other cards.
    var toolTitle: String?
    /// The tool the card asks about: the manager's name for its own tools, else as it is called.
    var toolDisplayName: String? {
        if let toolTitle, !toolTitle.isEmpty { return toolTitle }
        return toolName
    }
    /// What the hub calls an agent this app does not know (a runtime's own name, "DSH"; docs/integrations/runtimes.md).
    var agentLabelHint: String?
    /// The group of paired hubs it came from (docs/protocol/multi-hub.md); nil for the default group. The app's own.
    var hubGroup: String?
    /// The hub muted this agent or its space: stamped on the cards of GET /api/v1/interactions (#4360) so the
    /// answer-only watch hides them and never buzzes; the phone filters with its own mutes. Absent (an older hub,
    /// and every loud card: the hub sends it `omitempty`), the card shows as before.
    var muted: Bool {
        get { mutedFlag ?? false }
        set { mutedFlag = newValue }
    }
    /// What `muted` is stored as: optional, so a card without the key decodes (a synthesized `Bool` with a default
    /// still requires it, #4763) and encodes without it again.
    var mutedFlag: Bool?
    /// The assistant is deciding whether it may answer this question for the user (docs/assistant/assistant.md "Assistant
    /// answers questions first"): nothing was pushed yet, and an answer given here wins. The same card comes again
    /// without it, by `id`. On a permission, plan or terminal dialog (`screen`) card it means the card went to the
    /// supervisor of its Agent's task first (`supervisorHeld`).
    var delegating: Bool?
    /// A card the supervisor of its Agent's task holds: a permission, a plan or a terminal dialog (`screen`) the hub
    /// handed to the supervising conversation first (`routeAsk` in server/internal/assistant/ask_route.go sets
    /// `delegating`, and clears it when the supervisor passes the card up with `ask_escalate`). Until then it is the
    /// supervisor's, not the user's: it is no row of the Agents tab's Needs You and counts nowhere (the list, its header,
    /// its filter and every badge leave it out), and the app offers no way to answer it (`answerableHere`). This
    /// holds for routed terminal questions too. A `delegating`
    /// question is the other case, the assistant deciding whether it may answer for the user (`isDelegating`), and
    /// stays as it was: listed and answerable.
    var supervisorHeld: Bool { delegating == true && kind != .question }
    /// Whether this app offers ways to answer the card (its form, quick answers on a list's card, Siri's Approve First,
    /// the watch): not while its task's supervisor holds it (`supervisorHeld`), where the card says so instead.
    var answerableHere: Bool { !supervisorHeld }
    /// What the assistant filled in when it left the question to the user.
    var delegate: Delegate?
    /// A standing rule the hub suggests on a question a supervisor passed up (#4929, #5802); the card comes again
    /// without it once it was answered. Absent on every other card and from a hub before it.
    var suggestion: TodoDecisionRuleSuggestion?
    /// The manager that reported it (docs/protocol/protocol.md "Per-manager routing"). Once it is no longer pending
    /// the hub routes by the manager a request names, so Change Answer names this one.
    var manager: String?
    /// The authoritative interaction whose display-only copy this is. Conversation views keep both cards; aggregate
    /// pages, counts and arrival feedback count only the authoritative one.
    var mirrorOf: String? = nil
    var isDisplayMirror: Bool { mirrorOf?.isEmpty == false }
    /// An `elicitation` card's form or link, and who asks: the MCP server, where it is configured, and the subagent that
    /// called it, each only when the source gave it.
    var elicitation: ElicitationRequest?
    var mcpServerName: String?
    var mcpConfigSource: String?
    var agentID: String?
    var agentType: String?
    /// The asking session's `folded_under` (`Interaction.folded_under`). The card is shown on that parent. Absent from
    /// a hub without `sessions_hierarchy`, and on a card whose session is not folded.
    var foldedUnder: String? {
        get { foldedUnderText?.value }
        set { foldedUnderText = newValue.map(LenientText.init) }
    }
    /// The asking session's `folded_under_machine_id` when the ancestor lives on another computer.
    var foldedUnderMachineID: String? {
        get { foldedUnderMachineIDText?.value }
        set { foldedUnderMachineIDText = newValue.map(LenientText.init) }
    }
    /// How the asking session folds (`folded_as`): "worker", "side" (#7944).
    var foldedAs: String? {
        get { foldedAsText?.value }
        set { foldedAsText = newValue.map(LenientText.init) }
    }
    /// The side session whose chat shows the card when its session folds through one (`folded_side`, #7944, `SideFold`).
    var foldedSide: String? {
        get { foldedSideText?.value }
        set { foldedSideText = newValue.map(LenientText.init) }
    }
    /// What the hierarchy keys are stored as: a value of another type, or an empty one, reads as none and never drops the card.
    var foldedUnderText: LenientText? = nil
    var foldedUnderMachineIDText: LenientText? = nil
    var foldedAsText: LenientText? = nil
    var foldedSideText: LenientText? = nil

    /// A server-owned exact proposal. These fields never turn another approval into an Always grant.
    var approvalBatchID: String?
    var approvalItemID: String?
    var ownerProposal: Bool?
    var noExpiry: Bool?
    var ownerApprovalPhrases: [String]?
    /// True when the card has no interactive computer terminal or UI to hand back to; absent/false keeps hand-back.
    var noHandBack: Bool?
    /// True when the manager requires opening the complete card before offering quick Allow (`requires_review`).
    /// Additive: omitted or false on ordinary cards and older managers.
    var requiresReview: Bool? = nil
    /// Display-only evidence attached to an Assistant question. Its absence does not affect the answer.
    var contextView: InteractionContextView? = nil
    /// An explicit independent session review (`persona_session_review`) keeps its Markdown report and provenance
    /// beside the question-card fallback. Additive: older hubs omit them.
    var reviewReport: String? = nil
    var reviewCount: Int? = nil
    var reviewBlockingCount: Int? = nil
    var reviewerSessionID: String? = nil
    var reviewerLauncher: String? = nil
    var reviewerModel: String? = nil
    var reviewKind: ReviewKind? = nil
    var reviewContentHash: String? = nil
    var isSessionReview: Bool { kind == .question && toolName == CrossModelReviewWire.sessionReviewToolName }
    var ownerApprovalPhrase: String? {
        guard kind == .permission, ownerProposal == true, let approvalBatchID, !approvalBatchID.isEmpty,
              !machineID.isEmpty, !sessionID.isEmpty,
              let phrase = ownerApprovalPhrases?.first, !phrase.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        return phrase
    }

    var sessionKey: SessionKey { SessionKey(group: group, machineID: machineID, sessionID: sessionID) }
    /// The exact timestamp received from the hub; nil for a directly constructed card.
    var createdAtWire: String? { createdAtOccurrence.projectedValue }
    /// The computer of the session the card is shown on (the ancestor's machine for a cross-machine fold, else `machineID`).
    var requestHomeMachineID: String {
        guard let under = foldedUnder, !under.isEmpty else { return machineID }
        let targetMachine = (foldedUnderMachineID?.isEmpty == false) ? foldedUnderMachineID! : machineID
        if targetMachine == machineID && under == sessionID { return machineID }
        return targetMachine
    }
    /// The session the card is shown on. Answering still uses `id` and `sessionID`.
    var requestHome: String {
        guard let under = foldedUnder, !under.isEmpty else { return sessionID }
        let targetMachine = (foldedUnderMachineID?.isEmpty == false) ? foldedUnderMachineID! : machineID
        if targetMachine == machineID && under == sessionID { return sessionID }
        return under
    }
    /// Full cross-machine identity of the session the card is shown on.
    var requestHomeKey: SessionKey {
        SessionKey(group: group, machineID: requestHomeMachineID, sessionID: requestHome)
    }
    var machineRef: MachineRef { MachineRef(group: group, id: machineID) }

    var group: String {
        get { hubGroup ?? "" }
        set { hubGroup = newValue.isEmpty ? nil : newValue }
    }
    /// Unique across groups (`id` is the hub's, what resolve takes); for the default group just `id`.
    var uid: String { (hubGroup.map { $0 + "|" } ?? "") + id }

    /// The dialog to show: the hub's reading, else the app's own (older hubs).
    var screenDialog: ScreenParser.Dialog? { dialog?.parsed ?? screen.flatMap(ScreenParser.dialog) }

    enum CodingKeys: String, CodingKey {
        case id, kind, questions, plan, summary, format, screen, cwd, dialog, secret, fields, agent, reason, delegating, delegate, manager
        case mirrorOf = "mirror_of"
        case suggestion, canCancel = "can_cancel"
        case canQueueAnswer = "can_queue_answer", answerDelivery = "answer_delivery"
        case terminalOnly = "terminal_only", answerIn = "answer_in", questionSourceUnavailable = "question_source_unavailable"
        case planThen = "plan_then"
        case machineID = "machine_id", sessionID = "session_id", sessionTitle = "session_title", taskTitle = "task_title",
             createdAt = "created_at", expiresAt = "expires_at", toolName = "tool_name", toolUseID = "tool_use_id",
             toolInput = "tool_input", alwaysLabel = "always_label", alwaysKeys = "always_keys", alwaysHonored = "always_honored",
             readPathsUnconfirmed = "read_paths_unconfirmed",
             toolTitle = "tool_title", agentLabelHint = "agent_label", hubGroup = "app_hub_group",
             mutedFlag = "muted", elicitation, mcpServerName = "mcp_server_name", mcpConfigSource = "mcp_config_source",
             agentID = "agent_id", agentType = "agent_type", foldedUnderText = "folded_under",
             foldedUnderMachineIDText = "folded_under_machine_id", foldedAsText = "folded_as",
             foldedSideText = "folded_side", approvalBatchID = "approval_batch_id", approvalItemID = "approval_item_id",
             ownerProposal = "owner_proposal", noExpiry = "no_expiry", ownerApprovalPhrases = "owner_approval_phrases",
             noHandBack = "no_hand_back", requiresReview = "requires_review", senderOptions = "sender_options", defaultSender = "default_sender",
             editableText = "editable_text", lintReport = "lint_report", draftSHA256 = "draft_sha256",
             card, contextView = "context_view",
             reviewReport = "review_report", reviewCount = "review_count", reviewBlockingCount = "blocking_count",
             reviewerSessionID = "reviewer_session_id", reviewerLauncher = "reviewer_launcher",
             reviewerModel = "reviewer_model", reviewKind = "review_kind", reviewContentHash = "review_content_hash"
    }
}

nonisolated extension Interaction {
    // Keep the old missing/null date behavior and the memberwise initializer. The plain occurrence box avoids
    // Swift 6.2's property-wrapper restriction on nonisolated types; its raw text also drives encoding below.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        machineID = try c.decode(String.self, forKey: .machineID)
        sessionID = try c.decode(String.self, forKey: .sessionID)
        sessionTitle = try c.decodeIfPresent(String.self, forKey: .sessionTitle)
        taskTitle = try c.decodeIfPresent(String.self, forKey: .taskTitle)
        cwd = try c.decodeIfPresent(String.self, forKey: .cwd)
        kind = try c.decode(InteractionKind.self, forKey: .kind)
        let occurrence = try c.decodeIfPresent(InteractionOccurrenceDate.self, forKey: .createdAt) ?? InteractionOccurrenceDate()
        createdAt = occurrence.wrappedValue
        createdAtOccurrence = occurrence
        expiresAt = try c.decodeIfPresent(Date.self, forKey: .expiresAt)
        toolName = try c.decodeIfPresent(String.self, forKey: .toolName)
        toolUseID = try c.decodeIfPresent(String.self, forKey: .toolUseID)
        questions = try c.decodeIfPresent([Question].self, forKey: .questions)
        canCancel = try c.decodeIfPresent(Bool.self, forKey: .canCancel)
        canQueueAnswer = try c.decodeIfPresent(Bool.self, forKey: .canQueueAnswer)
        terminalOnly = try c.decodeIfPresent(Bool.self, forKey: .terminalOnly)
        if let rawAnswerIn = try? c.decodeIfPresent(String.self, forKey: .answerIn) {
            answerIn = AnswerApp(wire: rawAnswerIn)
        } else {
            answerIn = nil
        }
        questionSourceUnavailable = try c.decodeIfPresent(Bool.self, forKey: .questionSourceUnavailable)
        answerDelivery = try c.decodeIfPresent(String.self, forKey: .answerDelivery)
        plan = try c.decodeIfPresent(String.self, forKey: .plan)
        planThen = try c.decodeIfPresent(String.self, forKey: .planThen)
        toolInput = try c.decodeIfPresent(JSONValue.self, forKey: .toolInput)
        summary = try c.decodeIfPresent(String.self, forKey: .summary)
        format = try c.decodeIfPresent(String.self, forKey: .format)
        screen = try c.decodeIfPresent(String.self, forKey: .screen)
        dialog = try c.decodeIfPresent(ScreenDialog.self, forKey: .dialog)
        secret = try c.decodeIfPresent(Bool.self, forKey: .secret)
        fields = try c.decodeIfPresent([InteractionField].self, forKey: .fields)
        if toolName == "persona_settings", fields?.contains(where: { $0.secret == true }) != true {
            settingsApprovalDiff = SettingsApprovalPresentation.decode(toolInput)
        }
        agent = try c.decodeIfPresent(String.self, forKey: .agent)
        reason = try c.decodeIfPresent(String.self, forKey: .reason)
        alwaysLabel = try c.decodeIfPresent(String.self, forKey: .alwaysLabel)
        alwaysKeys = try c.decodeIfPresent([String].self, forKey: .alwaysKeys)
        alwaysHonored = try c.decodeIfPresent(Bool.self, forKey: .alwaysHonored)
        readPathsUnconfirmed = try c.decodeIfPresent(Bool.self, forKey: .readPathsUnconfirmed)
        toolTitle = try c.decodeIfPresent(String.self, forKey: .toolTitle)
        agentLabelHint = try c.decodeIfPresent(String.self, forKey: .agentLabelHint)
        hubGroup = try c.decodeIfPresent(String.self, forKey: .hubGroup)
        mutedFlag = try c.decodeIfPresent(Bool.self, forKey: .mutedFlag)
        delegating = try c.decodeIfPresent(Bool.self, forKey: .delegating)
        delegate = try c.decodeIfPresent(Delegate.self, forKey: .delegate)
        // One in a shape this build does not know never takes the card with it (`TodoDecisionRuleSuggestion`).
        suggestion = c.decodeLossyIfPresent(TodoDecisionRuleSuggestion.self, forKey: .suggestion)
        manager = try c.decodeIfPresent(String.self, forKey: .manager)
        mirrorOf = try c.decodeIfPresent(String.self, forKey: .mirrorOf)
        elicitation = try c.decodeIfPresent(ElicitationRequest.self, forKey: .elicitation)
        mcpServerName = try c.decodeIfPresent(String.self, forKey: .mcpServerName)
        mcpConfigSource = try c.decodeIfPresent(String.self, forKey: .mcpConfigSource)
        agentID = try c.decodeIfPresent(String.self, forKey: .agentID)
        agentType = try c.decodeIfPresent(String.self, forKey: .agentType)
        foldedUnderText = try c.decodeIfPresent(LenientText.self, forKey: .foldedUnderText)
        foldedUnderMachineIDText = try c.decodeIfPresent(LenientText.self, forKey: .foldedUnderMachineIDText)
        foldedAsText = try c.decodeIfPresent(LenientText.self, forKey: .foldedAsText)
        foldedSideText = try c.decodeIfPresent(LenientText.self, forKey: .foldedSideText)
        approvalBatchID = try c.decodeIfPresent(String.self, forKey: .approvalBatchID)
        approvalItemID = try c.decodeIfPresent(String.self, forKey: .approvalItemID)
        ownerProposal = try c.decodeIfPresent(Bool.self, forKey: .ownerProposal)
        noExpiry = try c.decodeIfPresent(Bool.self, forKey: .noExpiry)
        ownerApprovalPhrases = try c.decodeIfPresent([String].self, forKey: .ownerApprovalPhrases)
        noHandBack = try c.decodeIfPresent(Bool.self, forKey: .noHandBack)
        requiresReview = c.decodeLossyIfPresent(Bool.self, forKey: .requiresReview)
        contextView = kind == .question ? c.decodeLossyIfPresent(InteractionContextView.self, forKey: .contextView) : nil
        senderOptions = try c.decodeIfPresent([SenderOption].self, forKey: .senderOptions)
        defaultSender = try c.decodeIfPresent(String.self, forKey: .defaultSender)
        editableText = try c.decodeIfPresent(String.self, forKey: .editableText)
        // Lenient voice-lint decode: an unrecognized or malformed payload never drops the card.
        lintReport = c.decodeLossyIfPresent(VoiceLintReport.self, forKey: .lintReport)
        draftSHA256 = c.decodeLossyIfPresent(String.self, forKey: .draftSHA256)
        // One in a shape this build does not know never takes the card with it.
        card = c.decodeLossyIfPresent(PendingCard.self, forKey: .card)
        reviewReport = try c.decodeIfPresent(String.self, forKey: .reviewReport)
        reviewCount = c.decodeLossyIfPresent(Int.self, forKey: .reviewCount)
        reviewBlockingCount = c.decodeLossyIfPresent(Int.self, forKey: .reviewBlockingCount)
        reviewerSessionID = try c.decodeIfPresent(String.self, forKey: .reviewerSessionID)
        reviewerLauncher = try c.decodeIfPresent(String.self, forKey: .reviewerLauncher)
        reviewerModel = try c.decodeIfPresent(String.self, forKey: .reviewerModel)
        if let rawKind = try? c.decodeIfPresent(String.self, forKey: .reviewKind), !rawKind.isEmpty {
            reviewKind = ReviewKind(rawValue: rawKind)
        } else {
            reviewKind = nil
        }
        reviewContentHash = try c.decodeIfPresent(String.self, forKey: .reviewContentHash)
    }

    // Explicit rather than synthesized so created_at uses the occurrence box's exact RFC3339 text.
    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(id, forKey: .id)
        try c.encode(machineID, forKey: .machineID)
        try c.encode(sessionID, forKey: .sessionID)
        try c.encodeIfPresent(sessionTitle, forKey: .sessionTitle)
        try c.encodeIfPresent(taskTitle, forKey: .taskTitle)
        try c.encodeIfPresent(cwd, forKey: .cwd)
        try c.encode(kind, forKey: .kind)
        try c.encode(createdAtOccurrence, forKey: .createdAt)
        try c.encodeIfPresent(expiresAt, forKey: .expiresAt)
        try c.encodeIfPresent(toolName, forKey: .toolName)
        try c.encodeIfPresent(toolUseID, forKey: .toolUseID)
        try c.encodeIfPresent(questions, forKey: .questions)
        try c.encodeIfPresent(canCancel, forKey: .canCancel)
        try c.encodeIfPresent(canQueueAnswer, forKey: .canQueueAnswer)
        try c.encodeIfPresent(terminalOnly, forKey: .terminalOnly)
        try c.encodeIfPresent(answerIn?.rawValue, forKey: .answerIn)
        try c.encodeIfPresent(questionSourceUnavailable, forKey: .questionSourceUnavailable)
        try c.encodeIfPresent(answerDelivery, forKey: .answerDelivery)
        try c.encodeIfPresent(plan, forKey: .plan)
        try c.encodeIfPresent(planThen, forKey: .planThen)
        try c.encodeIfPresent(toolInput, forKey: .toolInput)
        try c.encodeIfPresent(summary, forKey: .summary)
        try c.encodeIfPresent(format, forKey: .format)
        try c.encodeIfPresent(screen, forKey: .screen)
        try c.encodeIfPresent(dialog, forKey: .dialog)
        try c.encodeIfPresent(secret, forKey: .secret)
        try c.encodeIfPresent(fields, forKey: .fields)
        try c.encodeIfPresent(agent, forKey: .agent)
        try c.encodeIfPresent(reason, forKey: .reason)
        try c.encodeIfPresent(alwaysLabel, forKey: .alwaysLabel)
        try c.encodeIfPresent(alwaysKeys, forKey: .alwaysKeys)
        try c.encodeIfPresent(alwaysHonored, forKey: .alwaysHonored)
        try c.encodeIfPresent(readPathsUnconfirmed, forKey: .readPathsUnconfirmed)
        try c.encodeIfPresent(toolTitle, forKey: .toolTitle)
        try c.encodeIfPresent(agentLabelHint, forKey: .agentLabelHint)
        try c.encodeIfPresent(hubGroup, forKey: .hubGroup)
        try c.encodeIfPresent(mutedFlag, forKey: .mutedFlag)
        try c.encodeIfPresent(delegating, forKey: .delegating)
        try c.encodeIfPresent(delegate, forKey: .delegate)
        try c.encodeIfPresent(suggestion, forKey: .suggestion)
        try c.encodeIfPresent(manager, forKey: .manager)
        try c.encodeIfPresent(mirrorOf, forKey: .mirrorOf)
        try c.encodeIfPresent(elicitation, forKey: .elicitation)
        try c.encodeIfPresent(mcpServerName, forKey: .mcpServerName)
        try c.encodeIfPresent(mcpConfigSource, forKey: .mcpConfigSource)
        try c.encodeIfPresent(agentID, forKey: .agentID)
        try c.encodeIfPresent(agentType, forKey: .agentType)
        try c.encodeIfPresent(foldedUnderText, forKey: .foldedUnderText)
        try c.encodeIfPresent(foldedUnderMachineIDText, forKey: .foldedUnderMachineIDText)
        try c.encodeIfPresent(foldedAsText, forKey: .foldedAsText)
        try c.encodeIfPresent(foldedSideText, forKey: .foldedSideText)
        try c.encodeIfPresent(approvalBatchID, forKey: .approvalBatchID)
        try c.encodeIfPresent(approvalItemID, forKey: .approvalItemID)
        try c.encodeIfPresent(ownerProposal, forKey: .ownerProposal)
        try c.encodeIfPresent(noExpiry, forKey: .noExpiry)
        try c.encodeIfPresent(ownerApprovalPhrases, forKey: .ownerApprovalPhrases)
        try c.encodeIfPresent(noHandBack, forKey: .noHandBack)
        try c.encodeIfPresent(requiresReview, forKey: .requiresReview)
        try c.encodeIfPresent(contextView, forKey: .contextView)
        try c.encodeIfPresent(senderOptions, forKey: .senderOptions)
        try c.encodeIfPresent(defaultSender, forKey: .defaultSender)
        try c.encodeIfPresent(editableText, forKey: .editableText)
        try c.encodeIfPresent(lintReport, forKey: .lintReport)
        try c.encodeIfPresent(draftSHA256, forKey: .draftSHA256)
        try c.encodeIfPresent(card, forKey: .card)
        try c.encodeIfPresent(reviewReport, forKey: .reviewReport)
        try c.encodeIfPresent(reviewCount, forKey: .reviewCount)
        try c.encodeIfPresent(reviewBlockingCount, forKey: .reviewBlockingCount)
        try c.encodeIfPresent(reviewerSessionID, forKey: .reviewerSessionID)
        try c.encodeIfPresent(reviewerLauncher, forKey: .reviewerLauncher)
        try c.encodeIfPresent(reviewerModel, forKey: .reviewerModel)
        try c.encodeIfPresent(reviewKind, forKey: .reviewKind)
        try c.encodeIfPresent(reviewContentHash, forKey: .reviewContentHash)
    }
}

nonisolated struct SettingsApprovalPresentation: Decodable, Hashable, Sendable {
    struct Labels: Decodable, Hashable, Sendable {
        let order, model, effort, permission, details: String
    }

    enum Change: String, Decodable, Hashable, Sendable {
        case added, removed, unchanged, moved

        var mark: String {
            switch self {
            case .added: "+"
            case .removed: "−"
            case .unchanged: "="
            case .moved: "↕"
            }
        }
    }

    struct Candidate: Decodable, Hashable, Sendable {
        let change: Change
        let changeLabel, order, launcher, model, effort, permission: String
        let modelId, options: String?
    }

    struct Field: Decodable, Hashable, Sendable {
        let label, before: String
        let after: String?
    }

    struct Group: Decodable, Hashable, Sendable {
        let title: String
        let candidates: [Candidate]?
        let fields: [Field]?
        let note: String?
    }

    let version: Int
    let labels: Labels
    let groups: [Group]
    let context: String?

    static func decode(_ input: JSONValue?) -> Self? {
        guard input?["redacted"]?.bool != true, let raw = input?["settings_diff"],
              let encoded = try? JSONEncoder().encode(raw) else { return nil }
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        guard let diff = try? decoder.decode(Self.self, from: encoded), diff.version == 1, !diff.groups.isEmpty,
              diff.groups.allSatisfy({ $0.candidates?.isEmpty == false || $0.fields?.isEmpty == false || $0.note?.isEmpty == false })
        else { return nil }
        return diff
    }
}

/// One outbound sender identity offered by the hub on a permission card, inbox reply/suggestion, or messaging thread
/// (`proto.SenderOption`, `GET /api/v1/inbox/{id}/senders`, `GET /api/v1/messaging/{source}/conversations/{id}/senders`).
nonisolated struct SenderOption: Codable, Hashable, Sendable, Identifiable {
    var key: String
    var label: String
    var detail: String? = nil
    var connector: String
    /// `"bot"` or `"user"`.
    var identity: String
    /// `"group"`, `"owner_dm"`, `"bot_dm"`, or `"unknown"`.
    var chatScope: String? = nil
    var disabled: Bool? = nil
    var unavailableReason: String? = nil
    var hint: String? = nil

    var id: String { key }
    var isDisabled: Bool { disabled == true || key.isEmpty }
    var isAvailable: Bool { !isDisabled }
    var isUserIdentity: Bool { identity == "user" }

    enum CodingKeys: String, CodingKey {
        case key, label, detail, connector, identity, disabled, hint
        case chatScope = "chat_scope"
        case unavailableReason = "unavailable_reason"
    }
}

/// The context the assistant filled in when it left a question to the user (`Interaction.delegate`, the hub's
/// proto.Delegate). Every field may be missing; an odd one never drops the card.
nonisolated struct Delegate: Codable, Hashable, Sendable {
    var links: [TodoCardLink]?
    var what: String?
    var whyNow: String?
    /// For a card with options, an option's exact label (several questions: their answers joined by `；`).
    var recommend: String?
    var cost: String?
    var reason: String?
    var deadline: Date?

    enum CodingKeys: String, CodingKey {
        case what, recommend, cost, reason, deadline, links
        case whyNow = "why_now"
    }

    init(what: String? = nil, whyNow: String? = nil, recommend: String? = nil, cost: String? = nil, reason: String? = nil,
         deadline: Date? = nil, links: [TodoCardLink]? = nil) {
        self.links = links
        self.what = what
        self.whyNow = whyNow
        self.recommend = recommend
        self.cost = cost
        self.reason = reason
        self.deadline = deadline
    }

    init(from decoder: Decoder) throws {
        let c = try? decoder.container(keyedBy: CodingKeys.self)
        links = c?.decodeLossyIfPresent([TodoCardLink].self, forKey: .links)
        what = c?.decodeLossyIfPresent(String.self, forKey: .what)
        whyNow = c?.decodeLossyIfPresent(String.self, forKey: .whyNow)
        recommend = c?.decodeLossyIfPresent(String.self, forKey: .recommend)
        cost = c?.decodeLossyIfPresent(String.self, forKey: .cost)
        reason = c?.decodeLossyIfPresent(String.self, forKey: .reason)
        deadline = c?.decodeLossyIfPresent(Date.self, forKey: .deadline)
    }
}

nonisolated struct InteractionField: Codable, Hashable, Sendable, Identifiable {
    var key: String
    var label: String
    var placeholder: String?
    var secret: Bool?
    var optional: Bool?
    var id: String { key }
}

nonisolated struct Resolution: Codable, Sendable, Equatable {
    var answers: [String: String]?
    var approve: Bool?
    var mode: String?
    var feedback: String?
    var allow: Bool?
    var always: Bool?
    var message: String?
    var keys: [String]?
    var text: String?
    var dismiss: Bool?
    /// Close a question whose interaction advertised `can_cancel`, without sending an answer or another action.
    var cancel: Bool?
    /// Keys before `text` (`keys` go after it): pick "Type something." by its number, then type.
    var preKeys: [String]?
    /// A screen dialog's option (Interaction.dialog): the node works out its keys, after checking the dialog is unchanged.
    var option: String?
    /// A multi-select screen dialog: the options to have checked when it is sent (`text`: its free-text field).
    var options: [String]?
    var values: [String: String]?
    /// "assistant" on a question the assistant answered for the user (the hub's history and its `already` reply); the
    /// app never sends it.
    var answeredBy: String?
    /// Why the assistant answered so (with `answeredBy`).
    var reason: String?
    /// An MCP form or link (`Elicitation.resolution`): accept, decline or cancel, and with a form's accept what was filled in.
    var action: String?
    var content: [String: JSONValue]?
    /// Chosen outbound sender key when `allow == true` on a `sender_options` card; never encoded on deny or Always.
    var selectedSender: String? = nil
    /// Edited outbound message body when `allow == true` and modified on an `editable_text` card; never encoded on deny or Always.
    var editedText: String? = nil
    /// Explicit owner acknowledgement of blocking voice-lint findings on a plain allow (`allow == true`, `always != true`).
    var ackHardBlocks: Bool? = nil
    /// Canonical LF-normalized SHA-256 digest of the exact approved outbound text (`allow == true`, `always != true`).
    var approvedTextSHA256: String? = nil
    /// Optional owner-selected reason when allowing edited text or denying an outbound draft.
    var editReason: VoiceLintEditReason? = nil
    /// Runtime-only exact proposal reply. Excluded from CodingKeys so it can never become an ordinary resolution field.
    var ownerApprovalPhrase: String? = nil

    enum CodingKeys: String, CodingKey {
        case answers, approve, mode, feedback, allow, always, message, keys, text, dismiss, cancel, option, options, values, reason, action, content
        case preKeys = "pre_keys", answeredBy = "answered_by"
        case selectedSender = "selected_sender", editedText = "edited_text"
        case ackHardBlocks = "ack_hard_blocks", approvedTextSHA256 = "approved_text_sha256", editReason = "edit_reason"
    }

    static let dismissed = Resolution(dismiss: true)
    static let cancelled = Resolution(cancel: true)

    static func permissionAllow(
        always: Bool = false,
        selectedSender: String? = nil,
        editedText: String? = nil,
        ackHardBlocks: Bool? = nil,
        approvedTextSHA256: String? = nil,
        editReason: VoiceLintEditReason? = nil
    ) -> Resolution {
        let sender = (!always ? selectedSender?.trimmingCharacters(in: .whitespacesAndNewlines) : nil)
        let edited = (!always ? editedText : nil)
        let validEdited = edited.flatMap { $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : $0 }
        let ack: Bool? = (!always && ackHardBlocks == true) ? true : nil
        let sha = (!always ? approvedTextSHA256?.trimmingCharacters(in: .whitespacesAndNewlines) : nil)
        let validSHA = sha?.isEmpty == false ? sha : nil
        let validReason: VoiceLintEditReason? = (!always && validEdited != nil) ? editReason : nil
        return Resolution(
            allow: true,
            always: always ? true : nil,
            selectedSender: sender?.isEmpty == false ? sender : nil,
            editedText: validEdited,
            ackHardBlocks: ack,
            approvedTextSHA256: validSHA,
            editReason: validReason
        )
    }

    static func permissionDeny(message: String? = nil, editReason: VoiceLintEditReason? = nil) -> Resolution {
        let trimmed = message?.trimmingCharacters(in: .whitespacesAndNewlines)
        return Resolution(
            allow: false,
            message: trimmed?.isEmpty == false ? trimmed : nil,
            editReason: editReason
        )
    }
}

nonisolated extension Resolution {
    /// Enforces wire protocol invariants on outbound permission fields: `selected_sender`, `edited_text`,
    /// `ack_hard_blocks`, and `approved_text_sha256` are encoded only for a plain allow (`allow == true`,
    /// `always != true`), and never on deny, dismiss, cancel, or Always; `edit_reason` is encoded only for an
    /// edited plain allow or a plain deny, and never on unedited Allow, Always, dismiss, or cancel.
    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encodeIfPresent(answers, forKey: .answers)
        try c.encodeIfPresent(approve, forKey: .approve)
        try c.encodeIfPresent(mode, forKey: .mode)
        try c.encodeIfPresent(feedback, forKey: .feedback)
        try c.encodeIfPresent(allow, forKey: .allow)
        try c.encodeIfPresent(always, forKey: .always)
        try c.encodeIfPresent(message, forKey: .message)
        try c.encodeIfPresent(keys, forKey: .keys)
        try c.encodeIfPresent(text, forKey: .text)
        try c.encodeIfPresent(dismiss, forKey: .dismiss)
        try c.encodeIfPresent(cancel, forKey: .cancel)
        try c.encodeIfPresent(preKeys, forKey: .preKeys)
        try c.encodeIfPresent(option, forKey: .option)
        try c.encodeIfPresent(options, forKey: .options)
        try c.encodeIfPresent(values, forKey: .values)
        try c.encodeIfPresent(answeredBy, forKey: .answeredBy)
        try c.encodeIfPresent(reason, forKey: .reason)
        try c.encodeIfPresent(action, forKey: .action)
        try c.encodeIfPresent(content, forKey: .content)
        let isPlainAllow = allow == true && always != true && dismiss != true && cancel != true
        let isPlainDeny = allow == false && dismiss != true && cancel != true
        if isPlainAllow {
            if let sender = selectedSender?.trimmingCharacters(in: .whitespacesAndNewlines), !sender.isEmpty {
                try c.encode(sender, forKey: .selectedSender)
            }
            let validEdited = editedText.flatMap { $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : $0 }
            if let edited = validEdited {
                try c.encode(edited, forKey: .editedText)
            }
            if ackHardBlocks == true {
                try c.encode(true, forKey: .ackHardBlocks)
            }
            if let sha = approvedTextSHA256?.trimmingCharacters(in: .whitespacesAndNewlines), !sha.isEmpty {
                try c.encode(sha, forKey: .approvedTextSHA256)
            }
            if validEdited != nil, let editReason,
               !editReason.rawValue.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                try c.encode(editReason, forKey: .editReason)
            }
        } else if isPlainDeny {
            if let editReason,
               !editReason.rawValue.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                try c.encode(editReason, forKey: .editReason)
            }
        }
    }
}

/// A terminal dialog read on the hub (server/internal/screen): what the card shows, and `rev`, which the node checks
/// before pressing anything for the answer.
nonisolated struct ScreenDialog: Codable, Hashable, Sendable {
    struct Option: Codable, Hashable, Sendable {
        var key: String
        var label: String
        var detail: String?
        var kind: String?
        /// Ticked at the computer (a multi-select box), or an answered question's pick.
        var checked: Bool?
        /// What is typed into the free-text field (`type_something`).
        var text: String?
    }
    struct Step: Codable, Hashable, Sendable {
        var label: String
        var done: Bool
    }
    var header: String?
    var question: String
    var detail: String?
    var options: [Option]
    var rev: String
    /// A multi-select question: check boxes, sent together by its `submit` row ("Submit", or "Next" when another
    /// question follows). Steps are the questions of its tab bar; review is the tab that submits them all
    /// (incomplete: one has no answer).
    var multi: Bool?
    var submit: String?
    var steps: [Step]?
    var review: Bool?
    var incomplete: Bool?
    /// A permission prompt for a shell command (#5266): the command, the agent's words for it (`description`), the boxed
    /// warning as Claude Code words it and what it is about (`risk`: "delete"), the countdown as on screen, what it does
    /// when it runs out (`deadline_action`: "deny" / "allow") and when, by the hub's clock. A hub before it sends none.
    var command: String?
    var commandDescription: String?
    var warning: String?
    var risk: String?
    var deadline: String?
    var deadlineAction: String?
    var deadlineAt: Date?
    /// Claude Code's "Held message from another session" (#25941): a message another session sent that this one holds
    /// for the owner's look (`HeldMessage`). Nil for any other dialog, and from a hub before it.
    var held: Held?

    /// What a held message's dialog is about (the hub's `dialogwire.Held`), every field optional: why it was held
    /// (`cause`: "no_mode", "mismatch", "setting"), the keys of its Deliver and Deny options ("" when the hub could not
    /// work them out), and, when the node sent it, who wrote it and its whole text. A field in a shape this build does not
    /// know is left out, never the dialog with it.
    struct Held: Codable, Hashable, Sendable {
        var cause: String?
        var deliver: String?
        var deny: String?
        var from: String?
        var fromRuntime: String?
        var fromSession: String?
        var text: String?

        enum CodingKeys: String, CodingKey {
            case cause, deliver, deny, from, text
            case fromRuntime = "from_runtime", fromSession = "from_session"
        }

        init(cause: String? = nil, deliver: String? = nil, deny: String? = nil, from: String? = nil, fromRuntime: String? = nil,
             fromSession: String? = nil, text: String? = nil) {
            self.cause = cause
            self.deliver = deliver
            self.deny = deny
            self.from = from
            self.fromRuntime = fromRuntime
            self.fromSession = fromSession
            self.text = text
        }

        init(from decoder: Decoder) throws {
            let c = try? decoder.container(keyedBy: CodingKeys.self)
            func field(_ key: CodingKeys) -> String? { c?.decodeLossyIfPresent(String.self, forKey: key) }
            self.init(cause: field(.cause), deliver: field(.deliver), deny: field(.deny), from: field(.from),
                      fromRuntime: field(.fromRuntime), fromSession: field(.fromSession), text: field(.text))
        }
    }

    enum CodingKeys: String, CodingKey {
        case header, question, detail, options, rev, multi, submit, steps, review, incomplete
        case command, commandDescription = "description", warning, risk, deadline
        case deadlineAction = "deadline_action", deadlineAt = "deadline_at", held
    }

    init(header: String? = nil, question: String, detail: String? = nil, options: [Option], rev: String,
         multi: Bool? = nil, submit: String? = nil, steps: [Step]? = nil, review: Bool? = nil, incomplete: Bool? = nil,
         command: String? = nil, commandDescription: String? = nil, warning: String? = nil, risk: String? = nil,
         deadline: String? = nil, deadlineAction: String? = nil, deadlineAt: Date? = nil, held: Held? = nil) {
        self.header = header
        self.question = question
        self.detail = detail
        self.options = options
        self.rev = rev
        self.multi = multi
        self.submit = submit
        self.steps = steps
        self.review = review
        self.incomplete = incomplete
        self.command = command
        self.commandDescription = commandDescription
        self.warning = warning
        self.risk = risk
        self.deadline = deadline
        self.deadlineAction = deadlineAction
        self.deadlineAt = deadlineAt
        self.held = held
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        header = try c.decodeIfPresent(String.self, forKey: .header)
        question = try c.decode(String.self, forKey: .question)
        detail = try c.decodeIfPresent(String.self, forKey: .detail)
        options = try c.decode([Option].self, forKey: .options)
        rev = try c.decode(String.self, forKey: .rev)
        multi = try c.decodeIfPresent(Bool.self, forKey: .multi)
        submit = try c.decodeIfPresent(String.self, forKey: .submit)
        steps = try c.decodeIfPresent([Step].self, forKey: .steps)
        review = try c.decodeIfPresent(Bool.self, forKey: .review)
        incomplete = try c.decodeIfPresent(Bool.self, forKey: .incomplete)
        command = try c.decodeIfPresent(String.self, forKey: .command)
        commandDescription = try c.decodeIfPresent(String.self, forKey: .commandDescription)
        warning = try c.decodeIfPresent(String.self, forKey: .warning)
        risk = try c.decodeIfPresent(String.self, forKey: .risk)
        deadline = try c.decodeIfPresent(String.self, forKey: .deadline)
        deadlineAction = try c.decodeIfPresent(String.self, forKey: .deadlineAction)
        deadlineAt = Self.decodeDeadlineAt(in: c)
        held = try c.decodeIfPresent(Held.self, forKey: .held)
    }

    /// Empty, unparseable, or placeholder timestamps decode as nil rather than failing the dialog or falling back to
    /// the 1970 epoch (`JSON.decoder`'s default for bad dates), so a bad `deadline_at` never shows an expired clock.
    private static func decodeDeadlineAt(in c: KeyedDecodingContainer<CodingKeys>) -> Date? {
        guard c.contains(.deadlineAt), (try? c.decodeNil(forKey: .deadlineAt)) != true else { return nil }
        if let raw = try? c.decode(String.self, forKey: .deadlineAt) {
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty, let date = JSON.parseDate(trimmed), date.isMeaningful else { return nil }
            return date
        }
        if let date = try? c.decode(Date.self, forKey: .deadlineAt), date.isMeaningful {
            return date
        }
        return nil
    }

    var parsed: ScreenParser.Dialog {
        var d = ScreenParser.Dialog(
            header: header.flatMap { $0.isEmpty ? nil : $0 }, question: question, detail: detail.flatMap { $0.isEmpty ? nil : $0 },
            options: options.map { o in
                let kind: ScreenParser.Dialog.Kind = o.kind == "type_something" ? .typeSomething : o.kind == "chat" ? .chat : .plain
                return .init(key: o.key, label: o.label, detail: o.detail.flatMap { $0.isEmpty ? nil : $0 }, kind: kind,
                             checked: o.checked ?? false, text: o.text.flatMap { $0.isEmpty ? nil : $0 })
            })
        if let steps, !steps.isEmpty { d.steps = steps.map { .init(label: $0.label, done: $0.done) } }
        d.multi = multi ?? false
        d.submit = submit
        d.review = review ?? false
        d.incomplete = incomplete ?? false
        d.notice = ScreenNotice(warning: warning, risk: risk, deadline: deadline,
                                deadlineAction: deadlineAction, deadlineAt: deadlineAt)
        d.commandAsk = CommandAsk(command: command, description: commandDescription, warning: warning, risk: risk,
                                  deadline: deadline, deadlineAction: deadlineAction, deadlineAt: deadlineAt)
        return d
    }
}
