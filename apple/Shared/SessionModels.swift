import Foundation
import PersonaWire

// Session, subagent, work-state, and undelivered-message wire models split from Models.swift.

nonisolated extension ModelsWireScope {
    /// New sources opt in to every operation; a partial capability object never grants missing permissions.
    /// `modes` alone is optional: an older hub omits it and the client keeps its agent-based fallback.
    struct SessionCapabilities: Codable, Hashable, Sendable {
        static let history = SessionCapabilities()
        private init() {
            read = true
            modes = false
            close = false
            rename = false
            model = false
            rewind = false
            rewindCode = false
            editInPlace = false
            queueSendNow = false
            queueEdit = false
            modelQueue = false
        }

        @DefaultFalse var read: Bool = false
        @DefaultFalse var send: Bool = false
        @DefaultFalse var interrupt: Bool = false
        @DefaultFalse var approve: Bool = false
        @DefaultFalse var answerQuestions: Bool = false
        @DefaultFalse var terminal: Bool = false
        @DefaultFalse var attach: Bool = false
        var modes: Bool? = nil
        var takeover: CodexTakeoverCapability? = nil
        /// Signed-in-device Claude takeover opt-in (`claude_takeover`, `proto.ClaudeTakeover`). Older peers omit it.
        @LossyOptional var claudeTakeover: ClaudeTakeoverCapability? = nil
        /// The node's word on closing, renaming, switching the model and rewinding (#6294; docs/protocol/protocol.md "Codex
        /// sources and capabilities"): a runtime's session has no terminal, yet does these where its runtime can. Nil from an
        /// older node, or a value this app cannot read: the app keeps its terminal rules (`Session.canClose`, `canRename`,
        /// `switchesModel`, `Rewind.block`).
        @LossyOptional var close: Bool? = nil
        @LossyOptional var rename: Bool? = nil
        @LossyOptional var model: Bool? = nil
        @LossyOptional var rewind: Bool? = nil
        /// Rewind Code and Chat as well (`rewind_code`).
        @LossyOptional var rewindCode: Bool? = nil
        /// In-place message editing (`edit_in_place`, #18238): server supports `target_item_id`, `edit_group_id`,
        /// `reuse_images_from_item_id`, and historical branch endpoints.
        @LossyOptional var editInPlace: Bool? = nil
        /// The conversation rewinds to any item, stops a running turn when asked, and answers a preview (`rewind_any_point`,
        /// `RewindPoint`). Nil from an older node or hub, and for other engines.
        @LossyOptional var rewindAnyPoint: Bool? = nil
        /// The permission modes an agent that is not Claude Code's takes (#8261, `permission_modes`: Paseo's Grok, OpenCode
        /// or Codex): `default`, its own approval, and `bypassPermissions` where it has an Allow Everything
        /// (`Session.listedModes`). Nil from an older node, on any other row, or a value this app cannot read.
        @LossyOptional var permissionModes: [String]? = nil
        /// The node's word on Send Now for this session's queue (`queue_send_now`, #27885; web `QueuePanel.tsx` `takesNow`):
        /// true for an Antigravity CLI pane, a Codex pane with a live app-server route or a Claude Code it drives, false for
        /// an external Codex owner or Codex Desktop. Nil from an older node, or a value this app cannot read: the app keeps
        /// its agent-based fallback (`Session.steersQueue`).
        @LossyOptional var queueSendNow: Bool? = nil
        /// The node's word on editing this session's queue (`queue_edit`; web `QueuePanel.tsx` `editable`): taking a queued
        /// message back to the composer, deleting one, or moving rows into a new order. A Cursor ACP runtime says true; an
        /// Antigravity CLI pane says false although its queue takes Send Now. Nil from an older node, or a value this app
        /// cannot read: the app keeps the web's fallback (`Session.canEditQueue`).
        @LossyOptional var queueEdit: Bool? = nil
        /// A model picked while the session works waits for its turn to end (`model_queue`, #38346; docs/protocol/protocol.md
        /// "Queuing a model change"): a Claude Code terminal, an Antigravity conversation. Nil from an older node, or a value
        /// this app cannot read: the model rows stay closed while it works (`SessionModes.modelBusy`).
        @LossyOptional var modelQueue: Bool? = nil
        #if os(iOS)
        var stopCause: String? = nil
        #endif

        enum CodingKeys: String, CodingKey {
            case read, send, interrupt, approve, terminal, attach, modes, takeover, close, rename, model, rewind
            case claudeTakeover = "claude_takeover"
            case answerQuestions = "answer_questions"
            case rewindCode = "rewind_code"
            case editInPlace = "edit_in_place"
            case rewindAnyPoint = "rewind_any_point"
            case permissionModes = "permission_modes"
            case queueSendNow = "queue_send_now"
            case queueEdit = "queue_edit"
            case modelQueue = "model_queue"
            #if os(iOS)
            case stopCause = "stop_cause"
            #endif
        }

        /// Projects per-session takeover state through the driver descriptor's unified `DriverTakeoverKind` (`w7-f5`).
        /// A legacy Codex `takeover` block never opts in to Claude takeover, and unrecognized kinds degrade to `nil`.
        func resolvedTakeover(for driver: ResolvedDriver) -> TakeoverCapability? {
            resolvedTakeover(wire: driver.takeover)
        }

        /// Projection for a session family, using the built-in descriptor's takeover declaration without constructing
        /// a full `ResolvedDriver` in view hot paths.
        func resolvedTakeover(family: DriverFamily) -> TakeoverCapability? {
            resolvedTakeover(wire: DriverDescriptorBuiltins.takeoverWire(for: family))
        }

        private func resolvedTakeover(wire wireTakeover: DriverTakeoverWire?) -> TakeoverCapability? {
            guard let wireTakeover, wireTakeover.supported, let kind = wireTakeover.kind else {
                return nil
            }
            switch kind {
            case .codex:
                guard let cap = takeover else { return nil }
                return TakeoverCapability(
                    kind: .codex,
                    running: cap.running,
                    canResume: cap.canResume,
                    reason: cap.reason,
                    appOwned: cap.appOwned ?? false
                )
            case .claude:
                guard let cap = claudeTakeover else { return nil }
                return TakeoverCapability(
                    kind: .claude,
                    running: cap.running,
                    canResume: cap.canResume,
                    reason: cap.reason
                )
            case .driver:
                if let cap = takeover {
                    return TakeoverCapability(
                        kind: .driver,
                        running: cap.running,
                        canResume: cap.canResume,
                        reason: cap.reason,
                        appOwned: cap.appOwned ?? false
                    )
                }
                if let cap = claudeTakeover {
                    return TakeoverCapability(
                        kind: .driver,
                        running: cap.running,
                        canResume: cap.canResume,
                        reason: cap.reason
                    )
                }
                return nil
            case .unknown:
                return nil
            }
        }
    }

    /// A session's work state (docs/assistant/agent-work.md): the hub triages each stopped turn into done or blocked on something
    /// named, with one line for the lists. Only `phase` is always there.
    struct WorkState: Codable, Hashable, Sendable {
        /// working / blocked / done.
        var phase: String
        /// Unified child-work counts (#29846): managed todos, native subagents, workflows and child sessions.
        /// A counts-only object from a newer hub keeps an empty `phase`.
        var running: Int? = nil
        var needsYou: Int? = nil
        var failed: Int? = nil
        var doneRecent: Int? = nil
        /// What a blocked one waits on: user (a decision), agent, external (a deploy, CI, a time), transient (a model error).
        var on: String? = nil
        /// One line for the lists: what it waits for, or what it concluded.
        var line: String? = nil
        var wait: String? = nil
        var then: String? = nil
        /// When the hub acts next on its own: Continue (transient) or a wake (external, agent).
        var wakeAt: Date? = nil
        /// When a usage limit resets (`resets_at`), for a wait on one.
        var resetsAt: Date? = nil
        var attempts: Int? = nil
        var max: Int? = nil
        /// The owner put off the work-card decision.
        @LossyOptional var deferred: Bool? = nil
        /// A recently finished turn nobody has seen. Hubs predating the flag omit it.
        var justFinished: Bool? = nil
        /// The agent it waits for.
        var agent: WorkAgent? = nil
        /// What the work produced: pull requests, commits, documents, builds (`WorkArtifact`). Nil from a hub without them.
        @LossyOptional var artifacts: [WorkArtifact]? = nil
        /// What the agent said of its own work as the turn ended (`Closeout`, #3612). A turn the hub could not call finished
        /// carries it with an empty `phase` and a line. Nil when it wrote none, and from a hub before closeouts.
        @LossyOptional var closeout: Closeout? = nil

        enum CodingKeys: String, CodingKey {
            case phase, on, line, wait, then, attempts, max, deferred, agent, artifacts, closeout
            case running, failed
            case needsYou = "needs_you", doneRecent = "done_recent"
            case wakeAt = "wake_at", resetsAt = "resets_at", justFinished = "just_finished"
        }

        /// A turn nobody can call finished (docs/assistant/agent-work.md "Closeout"): the hub publishes it with an empty
        /// phase, the closeout and a line saying why. It stays Unread and never counts as waiting.
        var notFinished: Bool { phase.isEmpty && closeout != nil && !(line ?? "").isEmpty }

        /// The hub waits it out: it wakes it (`wake_at`), or it wakes itself (its background tasks, a /loop). Waiting in the
        /// lists (the web's `hubWaits`, lib/work.ts).
        var hubWaits: Bool {
            guard phase == "blocked", on != "user" else { return false }
            return wakeAt != nil || (on == "external" && (wait ?? "").isEmpty && agent == nil)
        }
    }

    /// A compaction the user asked for (`Session.compaction`, the hub's proto.Compaction): its state, why it failed, and
    /// when it started and finished. Not a turn: the session's status stays as it was.
    struct CompactionRun: Codable, Hashable, Sendable {
        enum State: String, Codable, Sendable { case running, done, failed }
        var state: State
        var error: String? = nil
        @LossyOptional var startedAt: Date? = nil
        @LossyOptional var finishedAt: Date? = nil

        enum CodingKeys: String, CodingKey {
            case state, error
            case startedAt = "started_at", finishedAt = "finished_at"
        }
    }
}

typealias SessionCapabilities = ModelsWireScope.SessionCapabilities
typealias WorkState = ModelsWireScope.WorkState
typealias CompactionRun = ModelsWireScope.CompactionRun

nonisolated struct SessionTodoRef: Codable, Hashable, Sendable {
    var id: String
    var title: String
}

nonisolated enum SessionStatus: String, Codable, UnknownFallbackEnum {
    case idle, working, blocked, done, unknown, offline

    static func unknownFallback(_ rawValue: String) -> Self { .unknown }

    var isActive: Bool { self == .working || self == .blocked }
    var isLive: Bool { self != .offline }
}

nonisolated struct CodexTakeoverCapability: Codable, Hashable, Sendable {
    var running: Bool
    var canResume: Bool
    var reason: String? = nil
    var appOwned: Bool? = nil
    enum CodingKeys: String, CodingKey {
        case running, reason
        case canResume = "can_resume"
        case appOwned = "app_owned"
    }
}

nonisolated struct ClaudeTakeoverCapability: Codable, Hashable, Sendable {
    var running: Bool
    var canResume: Bool
    var reason: String? = nil
    enum CodingKeys: String, CodingKey {
        case running, reason
        case canResume = "can_resume"
    }
}

/// Resume in Terminal (#5521, docs/integrations/engines.md "Agents run in a terminal"): what the chat's ⋯ offers for an Agent
/// that isn't running, the one rule its ⋯, its stopped line and its terminal page go by (web `terminalResume`,
/// lib/agent-resume.ts). `Session.terminalResume(on:)` decides.
nonisolated enum TerminalResume: Equatable, Sendable {
    /// A stopped Agent: the node marks one so only where a terminal engine can host the resume.
    case available
    /// Not running, on a computer that enables no terminal engine (the empty engine set, #3302): offered disabled, saying so.
    case noEngine
    /// Not offered: it runs (in Persona's terminal or in one of its own: a second claude would write the same transcript),
    /// it starts, an assistant conversation, a desktop app's session (a message reopens it there, #4300), another source,
    /// or a row from an older node, which does not say.
    case hidden
}

/// Folded children of one session (`children` on a session row). Counts the hub omitted are zero.
nonisolated struct SessionChildren: Codable, Hashable, Sendable {
    var total: Int = 0
    var working: Int = 0
    var needsYou: Int = 0
    var workers: Int = 0
    /// Of them, the side sessions (`folded_as: "side"`, #7944) by their own states: how many, working, needing the user
    /// and with a result not looked at yet. Omitted from a hub without side folding, and when 0 (`SideFold`).
    var sides: Int = 0
    var sidesWorking: Int = 0
    var sidesNeedsYou: Int = 0
    var sidesUnread: Int = 0

    enum CodingKeys: String, CodingKey {
        case total, working, workers, sides
        case needsYou = "needs_you"
        case sidesWorking = "sides_working", sidesNeedsYou = "sides_needs_you", sidesUnread = "sides_unread"
    }

    init(total: Int = 0, working: Int = 0, needsYou: Int = 0, workers: Int = 0,
         sides: Int = 0, sidesWorking: Int = 0, sidesNeedsYou: Int = 0, sidesUnread: Int = 0) {
        self.total = total
        self.working = working
        self.needsYou = needsYou
        self.workers = workers
        self.sides = sides
        self.sidesWorking = sidesWorking
        self.sidesNeedsYou = sidesNeedsYou
        self.sidesUnread = sidesUnread
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        // An odd count reads as 0, never dropping the rollup.
        func count(_ key: CodingKeys) -> Int { c.decodeLossy(Int.self, forKey: key, default: 0) }
        total = count(.total)
        working = count(.working)
        needsYou = count(.needsYou)
        workers = count(.workers)
        sides = count(.sides)
        sidesWorking = count(.sidesWorking)
        sidesNeedsYou = count(.sidesNeedsYou)
        sidesUnread = count(.sidesUnread)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(total, forKey: .total)
        try c.encode(working, forKey: .working)
        try c.encode(needsYou, forKey: .needsYou)
        try c.encode(workers, forKey: .workers)
        // The side keys only when there are sides, as the hub sends them.
        if sides > 0 { try c.encode(sides, forKey: .sides) }
        if sidesWorking > 0 { try c.encode(sidesWorking, forKey: .sidesWorking) }
        if sidesNeedsYou > 0 { try c.encode(sidesNeedsYou, forKey: .sidesNeedsYou) }
        if sidesUnread > 0 { try c.encode(sidesUnread, forKey: .sidesUnread) }
    }
}

/// A native Codex speed choice advertised for this session. Labels stay localized in the client; these are wire metadata.
nonisolated struct SessionServiceTier: Codable, Hashable, Sendable {
    var id: String
    var name: String
    var description: String? = nil
}

nonisolated struct AgentArchiveSource: Codable, Hashable, Sendable {
    enum Kind: String, Codable, UnknownFallbackEnum {
        case user, assistant
        case spaceClose = "space_close", idleAPI = "idle_api", autoClosed = "auto_closed"
        case taskRetired = "task_retired", autoActive = "auto_active"
        case unknown

        static func unknownFallback(_ rawValue: String) -> Self { .unknown }
    }

    enum Action: String, Codable, UnknownFallbackEnum {
        case archive, unarchive, archiveClose = "archive_close", forceArchive = "force_archive"
        case spaceClose = "space_close", spaceCloseUndo = "space_close_undo"
        case idleArchive = "archive_idle", idleClose = "archive_idle_close", autoClosed = "auto_closed"
        case taskRetired = "task_retired", activityRestore = "activity_restore"
        case unknown

        static func unknownFallback(_ rawValue: String) -> Self { .unknown }
    }

    var kind: Kind
    var action: Action?
    var client: String?
    var device: String?
    var tool: String?
    var extensionName: String?

    enum CodingKeys: String, CodingKey {
        case kind, action, client, device, tool
        case extensionName = "extension"
    }
}

nonisolated struct Session: Codable, Identifiable, Hashable, Sendable {
    var machineID: String
    /// The computer currently executing this logical conversation when switched away from its logical `machineID`
    /// (`execution_machine_id`); nil when running on `machineID` or from older hubs.
    var executionMachineID: String? = nil
    var sessionID: String
    var title: String
    var cwd: String
    /// The node-verified physical directory used for workspace association.
    var workspaceCWD: String? = nil
    var status: SessionStatus
    var paneID: String?
    var tabID: String?
    var workspaceID: String?
    var agentName: String?
    /// The coding agent in the pane: "claude" (or nil, from older hubs), "codex" or "traex" (TRAE CLI);
    /// for a session a runtime lists (DSH…, docs/integrations/runtimes.md), the agent it runs.
    var agent: String? = nil
    var sourceKind: String? = nil
    var sourceThreadID: String? = nil
    var sourceInstanceID: String? = nil
    var parentThreadID: String? = nil
    /// A Codex subagent (`thread_spawn`, docs/integrations/codex.md), or a runtime's session another one started (a Paseo
    /// agent another agent created, #4494): `is_subagent`, the session that started it (`parent_session_id`) and the
    /// conversation at the top of its tree (`root_session_id`). The Agents list folds it under that session, as the Codex
    /// App and Android do (`Session.isSubtask`, `CodexTasks`). Nil from older nodes.
    var isSubagent: Bool? = nil
    /// Introduced by an agent (Codex, Antigravity, Claude, or Persona manager) rather than opened directly by the user.
    var agentIntroduced: Bool? = nil
    nonisolated var isAgentIntroduced: Bool { agentIntroduced == true || isSubagent == true }
    var parentSessionID: String? = nil
    /// The parent's computer when `parent_session_id` lives on another computer (cross-machine A2A / dispatch subagent).
    var parentMachineID: String? = nil
    var rootSessionID: String? = nil
    /// The session a question or approval is asking (`asking_parent_session_id`). The hub folds that child under it.
    var askingParentSessionID: String? = nil
    /// The parent this row folds under (`folded_under`), when the hub computed one. Empty from a hub without
    /// `sessions_hierarchy`, and for an orphan or a cycle. The row's own `state` is never replaced by the fold.
    var foldedUnder: String? = nil
    /// The parent's computer when `folded_under` lives on another computer (`folded_under_machine_id`); nil for same-machine.
    var foldedUnderMachineID: String? = nil
    /// How it folds (`folded_as`): "worker" for a tab worker, "side" for a Claude desktop app's side session (#7944).
    /// Absent otherwise.
    var foldedAs: String? = nil
    /// The side session whose chat a folded row belongs to when it folds through one and is not the side itself
    /// (`folded_side`: a side's own children and workers, #7944, `SideFold`). Absent otherwise.
    var foldedSide: String? = nil
    /// Durable A2A task ID that launched this subagent (`a2a_task_id`); nil for peer messages and non-A2A subagents.
    var a2aTaskID: String? = nil
    /// How a subagent session was created (`subagent_origin`: "native" | "a2a" | "dispatch" | "runtime" | "spawned").
    var subagentOrigin: String? = nil
    /// The session on the same machine this one was started from while staying a session of its own (`parent_agent_id`,
    /// #5935): a Claude desktop app's side chat, /btw question or spawned session. Nil from older nodes, and when empty.
    var parentAgentID: String? = nil
    /// Folded children of this row (`children`). Omitted when there are none. Counts use folded state; this stays.
    var children: SessionChildren? = nil
    /// When the child started (`started_at`). A card is placed by this, not by a later `updated_at`.
    var startedAt: Date? = nil
    /// The hub's session status was `interrupted`. `SessionStatus` has no such case (it would be `.unknown`).
    var wasInterrupted = false
    var readOnlyReason: String? = nil
    var capabilities: SessionCapabilities? = nil
    var attached: Bool? = nil
    /// Branch to New Chat works for it (a Claude Code conversation the node can copy, #2137); older nodes never say so.
    var canFork: Bool? = nil
    /// How Persona reaches a Codex in a terminal (docs/integrations/codex.md「Sessions on the daemon」): "app_server" (joined on its shared
    /// app-server) or "terminal" (its screen and session record); the note says why it is the terminal.
    var codexRoute: String? = nil
    var codexRouteNote: String? = nil
    /// What the hub says to call an agent this app does not know (a runtime's own name, "DSH"); nil for the known ones.
    var agentLabelHint: String? = nil
    /// The client the agent runs in (`agent_surface`, #6390): "desktop" (Claude's or Codex's desktop app) or "cli" (its
    /// command line); nil when the node cannot tell (an SDK, a runtime, an older node). The command line's mark carries </>.
    var agentSurface: String? = nil
    var launcher: String?
    /// The model the transcript's replies name; nil (or empty) until the first reply. Rows name `displayModel`.
    var model: String?
    /// The model the session was last asked to run (`requested_model`, #26373): what it was started with, or picked in
    /// the app since; "" for its launcher's default. Nil from an older node and for an observed session.
    var requestedModel: String? = nil
    /// Configured provider pick -> expected upstream echoed model ID mappings for this session's launcher (#43195).
    /// Nil when none is configured or from an older hub.
    var reportedModels: [String: String]? = nil
    /// Claude Code's permission mode and effort level right now (`SessionModes`); nil while unknown and for Codex
    /// (a Codex thread the hub drives through its app-server has an effort, never a mode).
    var permissionMode: String? = nil
    /// Queued permission mode waiting to take effect on the next restart or resume (`pending_permission_mode`).
    var pendingPermissionMode: String? = nil
    /// This Claude Code can be switched to bypassPermissions (Allow Everything) while it runs: its claude was started with
    /// a flag that puts that mode in its shift+tab cycle (`bypass_available`, #1379, read off the process by the node).
    /// False while unknown and from older hubs; then Allow Everything is only a start's choice.
    var bypassAvailable: Bool = false
    /// Allow Everything was picked for this Claude Code while it cannot reach it with shift+tab (`bypassAvailable` false):
    /// the node restarts it in that mode once its turn is over, resuming the same conversation (`bypass_pending`, #6476).
    /// Until then `permissionMode` stays the mode it runs in. False from older hubs.
    var bypassPending: Bool = false
    var effort: String? = nil
    var pendingEffort: String? = nil
    var effortChangeFailed: Bool? = nil
    /// The levels `effort` may be set to when they are not Claude Code's (`SessionModes.effortOptions`): a Codex thread
    /// the hub drives through its app-server, where only the effort changes (node/codex_effort.go). Nil elsewhere.
    var efforts: [String]? = nil
    /// The native Codex speed the hub last acknowledged (`service_tier`), nil while unknown. Never an optimistic pick.
    var serviceTier: String? = nil
    /// The native speed choices this session advertises (`service_tiers`), including `default` for Standard.
    var serviceTiers: [SessionServiceTier]? = nil
    /// The launcher / model / effort picked for this assistant conversation (#5033, `model_pick`); nil: it follows the
    /// Main chat default or keeps what it runs. Only the manager names it, on assistant conversations.
    var modelPick: ModelPick? = nil
    /// Pending terminal launcher/engine switch scheduled to run on the next owner composer message (`pending_switch`).
    var pendingSwitch: AgentPendingSwitchFields? = nil
    /// A model picked while it worked, waiting for its turn to end, or a failed one (`pending_model`, #38346).
    var pendingModel: QueuedModel? = nil
    /// Earlier engine legs for a terminal Agent that switched between Claude Code and Codex (`engine_history`).
    var engineHistory: [AgentEngineLegFields]? = nil
    /// What the model saw in the agent's latest reply, and the model's window (#3289, node: `context_tokens` /
    /// `context_window`, #2430); nil while the node cannot tell (no reply yet, a window it does not know, an older node).
    var contextTokens: Int? = nil
    var contextWindow: Int? = nil
    /// Claude Code's session-only ultracode switch (#3427, docs/protocol/protocol.md "Claude Code ultracode"): what the
    /// node last saw, nil while unknown (no evidence yet, an older node, not Claude); never what was asked for.
    var ultracode: Bool? = nil
    /// The node's reason (fixed text, in Chinese) why the switch is unavailable, was refused, could not be confirmed
    /// or still waits; nil when it has none.
    var ultracodeNote: String? = nil
    /// A switch request waits for the turn to end or the terminal's box to clear: it applies next turn. A queue flag,
    /// not the value asked for.
    var ultracodePending: Bool = false
    /// When a session that had it on was resumed with it off: the chat offers to turn it back on (never done by itself).
    var ultracodeLostAt: Date? = nil
    var startedByPersona: Bool
    var assistant: Bool
    /// A conversation moved out of its usual list and kept in the archive.
    var archived: Bool? = nil
    var archiveSource: AgentArchiveSource? = nil
    /// A permanent assistant conversation tombstone. Older hubs omit it.
    var deleted: Bool? = nil
    /// Guest conversation flag (`guest`, #18238); guest sessions do not support rewind or in-place editing.
    var guest: Bool? = nil
    /// Runtime/model switch currently in flight (`switching`, #18238); transiently blocks rewind/edit.
    var switching: Bool? = nil
    /// Server-reported pending input awaiting delivery (`pending_input`, #18238); transiently blocks rewind/edit.
    var pendingInput: Bool? = nil
    /// Manager-owned visibility; active supervised tasks are exempt.
    var hiddenByDirectory: Bool? = nil
    /// Conversation-dispatched Agent hidden from the Agents list while remaining under its owning conversation (#40686).
    var hiddenInAgents: Bool? = nil
    /// Orca bot ownership for a bot's chat (`bot`, #42034): id, name and whether this is the bot's open Home Chat.
    /// Absent for every other session and from older hubs.
    var bot: SessionBot? = nil
    /// A session belonging to an Orca bot (`Session.bot`, #42034).
    nonisolated var isBot: Bool { bot != nil }
    /// A bot's open Home Chat (`Session.bot?.home == true`, #42034).
    nonisolated var isBotHome: Bool { bot?.home == true }
    /// The assistant's space it belongs to (the hub's `space`, docs/assistant/health.md): `healthSpace` for a health conversation,
    /// nil for the assistant's own. Not a host's space (`spaceKind` / `spaceID` are herdr's and Orca's).
    var assistantSpace: String? = nil
    var spaceKind: String?
    /// Terminal host reported by the hub ("herdr", "herdr-core", "orca", "tern", "rex", "botmux"); optional on older hubs.
    var host: String? = nil
    /// The other engine hosts that have this session open too (docs/integrations/engines.md "Host sets"): this row's host
    /// owns it and takes its messages; nil when none, and from older nodes.
    var alsoOpenIn: [String]? = nil
    var spaceID: String?
    var spaceName: String?
    /// The node-reported role of the workspace (`space_role: "home"` for My terminals); nil for ordinary workspaces.
    var spaceRole: String? = nil
    var spaceIndex: Int?

    /// Whether this Agent runs inside the computer's home space (My terminals).
    var isHomeSpace: Bool { spaceRole == "home" }

    /// The space's localized display name: My terminals for the home space, raw `spaceName` for ordinary workspaces.
    var displaySpaceName: String? {
        isHomeSpace ? String(localized: "My terminals", comment: "Name of the computer's space for personal shell terminals") : spaceName
    }
    /// The space this one is nested under in its host (same machine and `spaceKind`): an Orca child worktree's parent
    /// (`parent_space_id`, #2073). Nil for a top-level space and from older nodes.
    var parentSpaceID: String? = nil
    var slotID: String?
    var slotName: String?
    var slotIndex: Int?
    /// The pane's place in its tab (`pane_index`, #2320): 0 is the top left one, the others split from it, whose agent is
    /// the tab's Started It. Nil when the host does not say (older nodes, hosts without layouts).
    var paneIndex: Int? = nil
    /// The main checkout of the repository `cwd` belongs to, when its host knows it (`repo_root`, #2840: Paseo keeps its
    /// worktrees under its own folder, whose paths name no repository). Group by repository uses it (`RepoPlace`).
    var repoRoot: String? = nil
    /// The top of the git working tree `cwd` is in (`repoRoot` for the main checkout) and the branch checked out there,
    /// as the node reads them (`worktree`, `branch`, #1805); nil from an older node. By Repository lists machine →
    /// project → branch → agents with them (`RepoPlace`).
    var worktree: String? = nil
    var branch: String? = nil
    /// The legacy state the hub still sends (`state`, frozen): read only by `AgentViewFallback` and the screens not yet
    /// moved to `agentView` (docs/plans/plan-typed-core.md, P5b).
    var state: AgentState
    /// Its five-phase view as the hub's manager computed it (`view`, docs/protocol/agent-states.md "Five phases"): nil
    /// from a hub without `agent_view`. Read through `agentView`, which falls back to `AgentViewFallback`.
    var view: AgentView? = nil
    var seenAt: Date?
    /// When the hub saw it enter its current state (`state_since`).
    var stateSince: Date? = nil
    var queued: [String]?
    /// Zero-based positions in `queued` whose delivery could not be confirmed after an interruption (#31848, #32222).
    /// Review or withdraw only; never sent by Send Now. Nil from older hubs or when all queued items are normal.
    var queuedUnconfirmed: [Int]? = nil
    /// The last this many queued messages came from other conversations and arrive when this turn ends (#4342).
    var queuedRelayed: Int? = nil
    /// Persona-sent client message IDs removed from a native runtime queue before ever executing
    /// (`withdrawn_queued_ids`): settles stale local outbox bubbles and send receipts without hiding transcript items.
    var withdrawnQueuedIDs: [String]? = nil
    /// In a Persona chat, the owner's messages that could not go in and that the assistant keeps and sends again by
    /// itself, oldest first (#10194): drawn as the owner's bubbles marked not delivered, on every device.
    var undelivered: [UndeliveredMessage]? = nil
    /// The user's own messages come first; only these can be edited, reordered, deleted or sent now.
    var ownQueuedCount: Int {
        let count = queued?.count ?? 0
        return count - min(max(queuedRelayed ?? 0, 0), count)
    }
    /// Valid zero-based positions in the user's own queue (`0..<ownQueuedCount`) whose delivery is unconfirmed (#32222),
    /// deduplicated while preserving the hub's order for the review edit guard (`expected_unconfirmed`).
    var unconfirmedQueuedIndexes: [Int] {
        guard let raw = queuedUnconfirmed, !raw.isEmpty else { return [] }
        let limit = ownQueuedCount
        var seen = Set<Int>()
        return raw.filter { $0 >= 0 && $0 < limit && seen.insert($0).inserted }
    }
    /// Set form of `unconfirmedQueuedIndexes` for O(1) row lookups.
    var unconfirmedQueuedPositions: Set<Int> { Set(unconfirmedQueuedIndexes) }
    /// Own queued messages eligible for Send Now (excluding unconfirmed review entries).
    var sendableOwnQueuedCount: Int { max(ownQueuedCount - unconfirmedQueuedPositions.count, 0) }
    /// True when at least one own queued message can be sent now without triggering `echo_unconfirmed`.
    var hasSendableQueued: Bool { sendableOwnQueuedCount > 0 }
    /// True when the user has own queued messages and every one of them is delivery-unconfirmed.
    var allOwnQueuedUnconfirmed: Bool { ownQueuedCount > 0 && sendableOwnQueuedCount == 0 }
    /// True when any own queued message is marked delivery-unconfirmed.
    var hasUnconfirmedQueued: Bool { !unconfirmedQueuedIndexes.isEmpty }
    /// Shells / subagents Claude left running in the background.
    var background: [BackgroundTask]?
    /// Bounded list summaries supply scalars instead of chat-only arrays. Nil means a complete/legacy row.
    var listWaiting: Bool? = nil
    var listBackgroundCount: Int? = nil
    var listRunningSubagents: Int? = nil
    var listRunningWorkflows: Int? = nil
    /// Summary projection (#3588): independent live jobs; zero clears cached activity.
    var listBackgroundTasksCount: Int? = nil
    /// Newest running workflow, without chat-only agent/phase arrays.
    var listWorkflowProgress: WorkflowRun? = nil
    /// The /loop driving this agent (it wakes itself up on a schedule).
    var loop: LoopInfo?
    /// The goal it works toward until it holds (Claude Code's /goal, a Codex thread goal; docs/integrations/agent-goal.md).
    var goal: GoalInfo?
    /// Agents it launched (the Agent tool); each reads like a session ("<id>@<agent id>").
    var subagents: [Subagent]?
    /// Multi-agent workflows it runs in the background (Claude Code's Workflow tool, `Workflow.swift`); nil from older hubs.
    var workflows: [WorkflowRun]? = nil
    /// The ports its processes listen on that answer HTTP (docs/operations/ports.md): its dev servers, opened through the hub.
    var ports: [ListeningPort]? = nil
    var updatedAt: Date?
    var lastText: String?
    /// What the agent's last reply asks the user (`asks`, #5096): the question or decision its closing words put to
    /// them, read off the whole reply (`lastText` is only its beginning). Nil when it asks nothing, and from older hubs.
    var asks: String? = nil
    /// It stopped on a question to the user nobody answered yet (`awaits_reply`, docs/protocol/agent-states.md "Awaiting your reply"): set by
    /// the hub on a Unread or Seen one; an Seen one is listed as Awaiting Reply, not folded with the idle ones. False from
    /// older hubs.
    var awaitsReply: Bool = false
    /// Its turn has ended and all it still runs in the background only waits (`sleep`, `gh … --watch`, `tail -f`; the
    /// hub's `background_waiting`, #6045): set only with `state` working, never while a subagent or workflow runs. False
    /// from older hubs. The rule is `waitsInBackground`.
    var backgroundWaiting: Bool = false
    /// Its turn has ended while background commands, subagents, Monitors or workflows it started still run (the hub's
    /// `background_working`, #2935): set only with `state` working. False from older hubs. A task counts it as waiting
    /// (`waitsToBeWoken`, #3274).
    var backgroundWorking: Bool = false
    /// When the session's background commands stopped using CPU or writing output. The hub omits it when they recover.
    var backgroundStalledSince: Date? = nil
    /// What it is doing when its latest step is a tool call no words came after (「在跑测试」「在读 tasks.go」), and since
    /// when; nil once it writes again. The hub's `activity` / `activity_at` (docs/protocol/protocol.md); older hubs send neither.
    var activity: String? = nil
    var activityAt: Date? = nil
    /// The manager's line for that step in the owner's language, without the Agent's own words, and the Agent's words it
    /// quotes (#24549; docs/protocol/protocol.md); an older hub sends neither. An In Progress row's line says the
    /// summary, the row opened the original.
    var activitySummary: String? = nil
    var activityOriginal: String? = nil
    /// The Agent's own task list (`plan`: Claude Code's TodoWrite, Codex's update_plan…): an In Progress row's step count
    /// and its opened checklist. Absent when it keeps none; older nodes send no items.
    var checklist: SessionChecklist? = nil
    var pendingInteractions: Int
    /// Changes whenever the transcript does: the app pulls sessions whose rev it has not synced (`AgentSync`).
    var rev: Int64?
    /// The next message Claude Code or the hub proposes after a turn, until it works again. A risky one is fill-in only.
    var suggestion: String?
    /// Whether the suggestion needs review before sending. Missing, null or malformed values are safe (not risky).
    var suggestionRisky: Bool = false
    /// Persona is still opening its tab and starting claude: messages sent now go in once it is ready.
    var starting: Bool? = nil
    /// A Codex opened with no first message: it runs in its terminal with no thread yet, so this row's id is the
    /// computer's. Its first message (text only) goes in here or in the terminal; then the row goes and the thread's comes
    /// in the same pane (docs/integrations/codex.md「Starting without a first message」).
    var awaitingFirstMessage: Bool? = nil
    /// Starting it failed (shown in the chat; sends get the same error).
    var startError: String? = nil
    /// The node refused the start with a code (launcher_missing / claude_missing in the new tab's shell, #1642): then
    /// `startError` is the hub's whole sentence for it, in the user's language, its remedy last. Nil from older hubs.
    var startErrorCode: String? = nil
    /// The refusal's details as strings (launcher, where, missing, pane_shell…).
    var startErrorArgs: [String: String]? = nil
    /// The todo this session is linked to, filled by the hub (docs/protocol/protocol.md).
    var todo: SessionTodoRef? = nil
    /// It works for a task the main conversation started while Settings › Assistant › Notify Main-Chat Tasks Only in the Main Chat was on (#1731):
    /// the main conversation tells the user about it, so it stays off the island, notifications, badges and the watch.
    /// The hub keeps it after the task is done; false from a hub without it.
    var quiet: Bool = false
    /// Why it waits for the user, in its host's words (a botmux attention's reason); only while it needs you.
    var attentionReason: String? = nil
    /// Its host stopped its turn on an error it will not retry by itself (a botmux notice), until a message goes in.
    var failureReason: String? = nil
    /// How the assistant's last turn failed (docs/protocol/protocol.md「Error body」, #3531): the words, their kind, and a code when it
    /// is the model's set-up to fix (not_logged_in / auth_failed / model_route / rate_limited). Nil when it answered and
    /// from older hubs.
    var turnError: String? = nil
    var turnErrorKind: String? = nil
    var turnErrorCode: String? = nil
    /// A subscription usage limit's reset time, and whether the CLI goes on by itself after it (`turn_error_resets_at`,
    /// `turn_error_resumes`; docs/assistant/agent-work.md "Usage limits"). Nil from older hubs and for other errors.
    var turnErrorResetsAt: Date? = nil
    var turnErrorResumes: Bool? = nil
    /// Where it lives outside Persona (a botmux session's Feishu topic): Open in Lark.
    var externalURL: String? = nil
    /// The channels messages came into it from, newest first ("wechat", "feishu"; docs/extensions/channels.md「Source markers」): the
    /// sidebar draws the latest one's mark. Nil from hubs without channels.
    var channels: [String]? = nil
    /// Who started an assistant conversation (#3266): "user" for the user's own, else what opened it ("inbox": the Inbox's
    /// AI twin, "routine": a scheduled task, "lark_agent": Lark /agent…). The sidebar keeps the others in Auto Chats. Nil
    /// from hubs that do not say, which list every conversation as before.
    var origin: String? = nil
    /// The extension whose token opened an assistant conversation (protocol.md「Origin of assistant chats」); nil for any
    /// other. Such a chat never attends a meeting (#2981).
    var openedBy: String? = nil
    /// The owner moved this Lark conversation to the Agents section (`listed_in_agents`, #37843): it is in All Chats and
    /// no longer in the sidebar's Recent. Nil from older hubs and for every other chat.
    var listedInAgents: Bool? = nil
    /// A side chat asked beside one of Persona's conversations (protocol.md "Assistant side chats"): it belongs to that
    /// conversation and is in no list of conversations.
    var isAsideChat: Bool { assistant && origin == "aside" }
    /// The owner's labels on one of Persona's conversations (`tags`, #9719), in their order; the sidebar's groups are
    /// tags too (`ConversationGroups`). Nil for a chat without any and from hubs that keep none.
    var tags: [String]? = nil
    /// What of `origin` opened it (`origin_ref`): for Lark /agent and another extension's, that extension's id, which the
    /// rows draw the icon of when `openedBy` is not there (`ConversationOpener`, #10358). Nil from hubs that do not say.
    var originRef: String? = nil
    /// The last compaction the user asked for in an assistant conversation (POST …/compact, #1727): running, done or
    /// failed. Nil from hubs without `assistant_compact`, and before the first one.
    var compaction: CompactionRun? = nil
    /// Where it stands in its work (docs/assistant/agent-work.md): set by the hub once it triaged a stopped turn. Nil from hubs
    /// without the triage, and before it triaged.
    var work: WorkState? = nil
    /// An assistant conversation set to run on the Agent SDK (#2455): `agentsdk` while it does; and why the node ran it
    /// on the CLI instead (「找不到 Node.js 22+」). Both nil otherwise.
    var runtime: String? = nil
    var runtimeFallback: String? = nil
    /// After an upstream refusal Claude Code moved the session to a fallback model, still in use (#4489): the card above
    /// the composer. And going back to the configured model, while that is pending. Nil from older hubs.
    var modelFallback: ModelRefusal? = nil
    var modelRestore: ModelRestore? = nil
    /// The manager it belongs to (docs/protocol/protocol.md "Per-manager routing"); nil from hubs with one manager and
    /// older ones. Requests the hub routes by the manager they name (its answered questions) name it.
    var manager: String? = nil
    /// The group of paired hubs it came from (docs/protocol/multi-hub.md); nil for the default group. The app's own.
    var hubGroup: String? = nil

    /// Awaiting Reply (#5096): seen, stopped on a question to the user nobody answered yet, and not muted. The one rule
    /// for the lists' order and folds (`AgentListOrder.awaitsReply`) and for every word, color and question a row shows:
    /// a muted one is plain Seen everywhere, so callers say whether it is muted.
    func awaitsYourReply(muted: Bool) -> Bool { agentView.asksSeen && !muted }
    func isJustFinished(muted: Bool) -> Bool { agentView.isJustFinished && !muted }

    /// Group actions check mute preferences only for flagged idle rows. Marking it seen changes nothing here: the hub's
    /// next list says it is seen (an optimistic update never invents a state, docs/plans/plan-typed-core.md 2.4).
    func needsSeen(muted: @autoclosure () -> Bool = false) -> Bool {
        agentView.isUnseen || (isJustFinished(muted: false) && !muted())
    }

    /// Waiting in the background (#6045): working, but all it runs is waiting. Shown apart from Working and lighter, and
    /// left out of Working's counts and filter; whatever acts on a working agent (stop, queue) still treats it as one.
    /// A list copy whose state was rewritten to working because a child is working is not waiting in the background.
    var waitsInBackground: Bool {
        agentView.waitsInBackground && (children?.working ?? 0) == 0 && (children?.needsYou ?? 0) == 0
    }

    /// A finished turn can still have stalled commands even when the hub has settled the session as Idle or Unread.
    var backgroundCommandStallSince: Date? { backgroundWaiting ? nil : backgroundStalledSince }

    /// As in the Web list, the hint annotates Working without changing the row's state or counts.
    var workingRowStalledSince: Date? {
        guard let since = backgroundCommandStallSince, backgroundWorking, agentView.phase == .working else { return nil }
        return since
    }

    /// How many subagents the row says are running: its own reported count and its working folded children, once.
    var shownRunningChildren: Int { ChildSessions.shownRunning(self) }
    /// Unified parent-row rollup for subagents: Needs you > Running > quiet.
    var childRollup: ChildSessions.Rollup { ChildSessions.childRollup(self) }
    /// Its turn ended, yet something brings it back, so its task waits rather than stopped (#3274; the hub's agentWaits):
    /// only its background work runs and will report back, or the hub waits out another agent, a deploy / CI / a time,
    /// or a moment's model failure for it and wakes it (work blocked on anything but the user).
    var waitsToBeWoken: Bool {
        if state == .working { return backgroundWorking || backgroundWaiting }
        guard state != .needsYou, state != .unread, let work, work.phase == "blocked" else { return false }
        return work.on == "agent" || work.on == "external" || work.on == "transient"
    }
    /// What it waits for, in its own words, while it waits to be woken.
    var waitLine: String? {
        guard waitsToBeWoken, let work, work.phase == "blocked" else { return nil }
        let line = (work.line ?? work.wait ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        return line.isEmpty ? nil : line
    }
    /// The state counts and the quick filters go by: one that only waits in the background is counted with the quiet
    /// ones, not as Working (#6045).
    /// Read off its view (`AgentView.legacyState`) for the screens that still take a legacy state.
    var countedState: AgentState { waitsInBackground ? .idle : agentView.legacyState }
    /// Unique across groups; for the default group exactly what it always was.
    var id: String { (hubGroup.map { $0 + "|" } ?? "") + machineID + "/" + sessionID }
    /// What lists sort by, newest first: a working agent's updated_at moves on every step, so working ones keep
    /// the time they started working and stay put.
    var sortDate: Date { (agentView.phase == .working ? stateSince : nil) ?? updatedAt ?? .distantPast }
    var key: SessionKey { SessionKey(group: group, machineID: machineID, sessionID: sessionID) }
    var machineRef: MachineRef { MachineRef(group: group, id: machineID) }
    /// The computer that currently executes this conversation: `executionMachineID` when switched, else `machineID`.
    var effectiveMachineID: String {
        executionMachineID.flatMap { $0.isEmpty ? nil : $0 } ?? machineID
    }
    /// The `MachineRef` of the computer currently executing this conversation.
    var executionMachineRef: MachineRef { MachineRef(group: group, id: effectiveMachineID) }
    /// The group it came from ("" = the default group).
    var group: String {
        get { hubGroup ?? "" }
        set { hubGroup = newValue.isEmpty ? nil : newValue }
    }
    var folderName: String { (cwd as NSString).lastPathComponent }

    /// The health space's name on the wire (`space: "health"`, docs/assistant/health.md).
    static let healthSpace = "health"
    /// A conversation of the health space: kept off the Persona page's lists, shown on Health.
    var isHealth: Bool { assistantSpace == Self.healthSpace }
    /// A conversation of any of the assistant's spaces, health's included (#13500): kept off the Persona page's lists.
    var inSpace: Bool { assistantSpace != nil }
    /// A conversation of a domain space other than health's (#13500, docs/apple/ios.md "Domain spaces").
    var isDomainSpace: Bool { inSpace && !isHealth }

    var hasSource: Bool { !(sourceKind ?? "").isEmpty }
    var canRead: Bool { !hasSource || capabilities?.read == true }
    // An Agent's own row with capabilities is one the node says what it can do (a stopped Agent: read and terminal only,
    // #4754); without them it can do everything, as before.
    /// Local provenance, never read from the hub or encoded into a list snapshot.
    var unlisted = false
    var isArchivedAgent: Bool { !assistant && archived == true }
    var canSend: Bool { !isArchivedAgent && (capabilities.map(\.send) ?? !hasSource) }
    var canInterrupt: Bool { capabilities.map(\.interrupt) ?? !hasSource }
    var canApprove: Bool { capabilities.map(\.approve) ?? !hasSource }
    var canTerminal: Bool { capabilities.map(\.terminal) ?? !hasSource }
    /// Close it (#6294, the web's `sessionCan(s, "close")`): the node's `capabilities.close` where it says (a runtime's
    /// session closes without a terminal), else a terminal's, as before (an older node).
    var canClose: Bool { capabilities?.close ?? canTerminal }
    /// Rename it: the node's `capabilities.rename` where it says, else a terminal's (its tab and Claude's /rename).
    var canRename: Bool { capabilities?.rename ?? canTerminal }
    /// Its model can be switched (#3119; the web's `canSwitchModel`): where the node says so
    /// (`capabilities.model`: a runtime's session takes a pick through POST …/modes, #6294), for a stopped Claude
    /// Code terminal session whose pick is saved for next start (#28681), or for live Claude Code in a terminal pane.
    /// Never an assistant conversation (its own chip) or an uneditable read-only session.
    var switchesModel: Bool {
        guard !assistant else { return false }
        if canEditStoppedClaudeModel { return true }
        guard canSend else { return false }
        if let said = capabilities?.model { return said }
        return canTerminal && paneID != nil && isClaude && !isTraex
    }
    /// A model pick goes through POST …/modes rather than a typed `/model` (#6294): the node said it takes one. Such a
    /// session's menus offer its launcher's list only, never Claude Code's fixed aliases.
    var picksModelByModes: Bool { capabilities?.model == true }
    /// Whether picking a model from the menu must call `POST …/modes` instead of sending `/model <id>` as a chat message.
    var sendsModelViaModes: Bool { picksModelByModes || canEditStoppedClaudeModel }
    /// `/model` typed as a message switches its model: live Claude Code in a terminal pane, which reads the command itself
    /// (the web's `paneClaude && canSwitchModel`). Only such a session gets `/model` in the composer's "/" list. A
    /// runtime's session (Paseo's Grok, #8144) or a stopped session uses `POST …/modes` instead.
    var takesModelCommand: Bool { canSend && status.isLive && switchesModel && isClaude && !hasSource && paneID != nil && canTerminal }
    /// Rewind Code and Chat is offered as well (the web's `rewind_code ?? !rewind`): the node's `rewind_code` where it
    /// declares rewind (#6294); a Claude terminal, which declares nothing, keeps both choices.
    var rewindsCode: Bool { capabilities?.rewindCode ?? (capabilities?.rewind != true) }
    /// An Agent of a terminal engine the node has no reader for (#6170): a CLI such as Kiro or gemini, or a pi / omp /
    /// opencode without Persona's extension. The node says so with `read_only_reason` on the row (node sessions.go
    /// `otherAgent`, pi.go, opencode.go); a pi or opencode with its extension has none and keeps its chat. Its terminal is the
    /// useful view, so the chat offers it at once.
    var isTerminalOnly: Bool {
        !assistant && !hasSource && canTerminal && !isClaude && !isCodex && !isTraex && !isStopped && !(readOnlyReason ?? "").isEmpty
    }
    /// A stopped Agent (#4754): its conversation and terminal stay, it takes no messages; Resume on its terminal page runs
    /// it again (node stopped.go). A Codex thread nothing has open is marked the same way (node codex_registry.go, #5521),
    /// though its row keeps its Codex history source.
    var isStopped: Bool {
        // "interrupted" (cut off by a restart) reads as unknown here; only the node's stopped rows carry capabilities.
        guard !assistant, let c = capabilities, !c.send, status == .offline || status == .unknown else { return false }
        return c.terminal && (!hasSource || sourceKind == "codex_history")
    }
    var canAttach: Bool { hasSource && capabilities?.attach == true && attached != true }
    /// Delete Chat (docs/protocol/protocol.md `DELETE /sessions`) only for one that is not running: offline, finished (seen or not) or unknown,
    /// not still starting, and not the assistant's (those archive). What the hub hides once deleted (`stillDeleted`).
    var canDelete: Bool { !unlisted && !assistant && starting != true && (status == .offline || status == .done || status == .idle || status == .unknown) }
    var sourceLabel: String? {
        switch sourceKind {
        case "codex_app_server": String(localized: "Codex live")
        case "identity_conflict": String(localized: "Identity conflict")
        case "codex_history": String(localized: "Codex history")
        case "claude_bg": String(localized: "Claude background")
        // Claude outside Persona's terminals (docs/integrations/claude-integration.md "Claude outside Persona's terminals")
        case "claude_desktop": String(localized: "Claude desktop app")
        case "claude_cli": String(localized: "Claude in a terminal")
        case "runtime": agentLabel // an agent runtime's session (docs/integrations/runtimes.md): its own name, "DSH"
        case .some(let kind) where !kind.isEmpty: kind
        default: nil
        }
    }
    private static let nodeReadOnlyPrefix = "仅查看：" // i18n-ignore: the node's prefix it strips

    var sourceSubtitle: String? {
        guard let sourceLabel else { return nil }
        let detail = sourceKind == "identity_conflict" ? nil : agentName.flatMap { $0.isEmpty ? nil : $0 }
        let label = detail.map { sourceLabel + " · " + $0 } ?? sourceLabel
        // The node writes some reasons with their own "View only: " in Chinese, which this line adds already (#7803;
        // Android's `READ_ONLY_PREFIX`).
        let given = readOnlyReason.map { $0.hasPrefix(Self.nodeReadOnlyPrefix) ? String($0.dropFirst(Self.nodeReadOnlyPrefix.count)) : $0 }
        let reason = given.map { $0.trimmingCharacters(in: .whitespaces) }.flatMap { $0.isEmpty ? nil : $0 }
            ?? String(localized: "Sending isn't allowed from this source yet")
        return canSend ? label : String(localized: "\(label) · View only: \(reason)", comment: "A session's source, and why it can only be viewed")
    }

    /// The host tool it lives in, from its pane ref: `botmux:…`, `orca:…`, `herdr-core:…`, `tern:…`; any other pane is
    /// herdr's (its ids go bare and may hold a colon); nil without a pane. Keep the kinds in step with Kinds in
    /// server/internal/host/host.go.
    var hostKind: String? { paneID.flatMap(Self.hostKind(pane:)) }

    /// `hostKind` of a pane id; nil for an empty one.
    static func hostKind(pane paneID: String) -> String? {
        guard !paneID.isEmpty else { return nil }
        let kind = paneID.firstIndex(of: ":").map { String(paneID[..<$0]) } ?? ""
        return ["orca", "herdr-core", "botmux", "tern", "rex"].contains(kind) ? kind : "herdr"
    }

    /// Where it was opened (#2526): a botmux session is a Feishu group's topic, a terminal engine's pane (herdr, Herdr
    /// App, Orca, Tern, Rex) a terminal, an Orca chat (Orca's own conversation, no terminal) a desktop app (#17056, the
    /// web's `sessionSource`); nil for the rest (other runtimes and apps), which carry no source label.
    var source: SessionSource? {
        if isOrcaChat { return .desktop }
        switch hostKind {
        case "botmux": return .feishu
        case "herdr", "herdr-core", "orca", "tern", "rex": return .terminal
        default: return nil
        }
    }

    /// An Orca chat: Orca's own conversation around an agent, listed by the node's Orca bridge with no terminal (#17056,
    /// Android's `isOrcaChat`).
    var isOrcaChat: Bool { sourceKind == "runtime" && sourceInstanceID == MachineEngine.orca.rawValue }

    /// The engine its terminal or its workspace is in, by name, for the words that say where its tab or workspace is
    /// renamed or that it isn't running there (#17056, the web's `sessionEngineName`): its pane's host, else its space's
    /// kind when that is an engine (an Orca chat has no pane), else herdr.
    var engineName: String { Self.engineName(host: hostKind, spaceKind: spaceKind) }

    /// `engineName` for a pane's host or a space's kind, either of which may be missing.
    static func engineName(host: String?, spaceKind: String?) -> String {
        let kind = host ?? spaceKind ?? ""
        let known = MachineEngine.allCases.contains(MachineEngine(rawValue: kind))
        return MachineEngine.displayName(known ? kind : MachineEngine.herdr.rawValue)
    }

    /// Driver facts resolved via descriptor priority and built-in/legacy fallback.
    var resolvedDriver: ResolvedDriver {
        resolveDriver(agent: agent, sourceKind: sourceKind, defaultToClaudeWhenEmpty: true)
    }

    /// Stack-light family resolution for hot predicates.
    var resolvedFamily: DriverFamily {
        resolveDriverFamily(agent: agent, sourceKind: sourceKind, defaultToClaudeWhenEmpty: true)
    }

    /// Unified per-session takeover capability projected through `resolvedDriver` (`w7-f5`).
    var takeoverCapability: TakeoverCapability? {
        guard !canSend else { return nil }
        return capabilities?.resolvedTakeover(family: resolvedFamily)
    }

    /// Whether this session offers an executable in-place takeover flow from the app.
    var offersTakeover: Bool {
        guard let cap = takeoverCapability, cap.isExecutable else { return false }
        return cap.canResume
    }

    /// Whether this session offers "Continue in a new session" alongside takeover (Codex).
    var offersTakeoverContinuation: Bool {
        guard let cap = takeoverCapability, cap.isExecutable else { return false }
        return cap.supportsContinuation
    }

    var isCodex: Bool { resolvedFamily == .codex }
    /// Canonical terminal TRAE CLI (`agent == "traex"`), keeping terminal-mark compatibility for share/export.
    var isTraex: Bool { agent == "traex" }
    var isAgy: Bool { resolvedFamily == .agy }
    static let traeCLIName = DriverDescriptorBuiltins.traex.effectiveDisplayName ?? "TRAE CLI"
    /// Display labels sent for this agent during rolling upgrades.
    static func isTraeCLIName(_ label: String) -> Bool {
        DriverDescriptorBuiltins.traex.matchesIdentity(label)
    }
    /// Claude Code (or an older hub that does not name the agent): what the Claude-only controls (modes, /clear,
    /// /model) are for. Any other agent — named or not yet known to this app — does not get them.
    var isClaude: Bool { resolvedFamily == .claude }
    /// Its queue can be sent now (Send Now, #6088, #27885), as on the web (`QueuePanel.tsx` `takesNow`): the node's
    /// `capabilities.queue_send_now` where it says, within what can be sent here at all. An older node that omits it
    /// keeps the web's fallback: a Persona conversation, or a Claude Code, Antigravity CLI or Codex that is not a
    /// runtime's session; the node answers `send_now_unsupported` where its CLI has no send-now after all.
    var steersQueue: Bool {
        guard canSend else { return false }
        if let declared = capabilities?.queueSendNow { return declared }
        return assistant || (sourceKind != "runtime" && (isClaude || isCodex || isAgy))
    }
    /// Its own queued messages can be edited — taken back to the composer, deleted, or reordered — as on the web
    /// (`QueuePanel.tsx` `editable`): the node's `capabilities.queue_edit` wins. An older node that omits it keeps the
    /// web's fallback, a Persona conversation or a non-runtime source whose agent is not Antigravity CLI (its queue
    /// takes Send Now but not an edit or a new order).
    var canEditQueue: Bool {
        guard canSend else { return false }
        if let declared = capabilities?.queueEdit { return declared }
        let runtimeSource = !assistant && sourceKind == "runtime"
        return !runtimeSource && !isAgy
    }
    /// Its queued messages move up and down (#6088): a Claude Code in a terminal pane, whose queue the node re-types in
    /// the new order, or a Persona conversation; a node's explicit `queue_edit` decides for every other agent, so a
    /// Cursor ACP queue that declares it can reorder too. Send Now reaches further (`steersQueue`): an Antigravity
    /// CLI's queue takes Send Now but not a new order (its node says `queue_edit: false`).
    var reordersQueue: Bool {
        guard canSend else { return false }
        if let declared = capabilities?.queueEdit { return declared }
        return assistant || (isClaude && !hasSource && paneID != nil)
    }
    /// Whether this session is a stopped Claude Code terminal session whose permission mode, model,
    /// and effort can be persisted now to take effect on its next start (#28681).
    var stoppedClaudeModes: Bool {
        guard isStopped, isClaude, !hasSource, canTerminal,
              !isArchivedAgent, archived != true, deleted != true, guest != true, isSubagent != true,
              starting != true, agentSurface != "desktop",
              !(takeoverCapability?.isExecutable ?? false) else { return false }
        return capabilities?.modes != false || capabilities?.model != false
    }
    /// Whether this stopped Claude Code terminal session can save permission mode or effort for its next start.
    var canEditStoppedClaudeModes: Bool { stoppedClaudeModes && capabilities?.modes != false }
    /// Whether this stopped Claude Code terminal session can save a model choice for its next start.
    var canEditStoppedClaudeModel: Bool { stoppedClaudeModes && capabilities?.model != false }
    /// A declared modes capability wins, including a runtime such as Orca or agy; an older hub that omits it keeps the old rule.
    /// As on the web, a live non-assistant or an assistant can edit modes, and a stopped Claude terminal session persists
    /// them for its next start (#28681).
    var canChangeModes: Bool {
        if canSend { return (assistant || status.isLive) && (capabilities?.modes ?? (assistant || isClaude)) }
        return canEditStoppedClaudeModes
    }
    /// The permission modes an agent that is not Claude Code's switches between (#8261, `capabilities.permission_modes`:
    /// Paseo's Grok, OpenCode or Codex): its own approval and Allow Everything. Only with two or more, never for a
    /// Persona conversation, nor where Claude Code's modes stand (`capabilities.modes`, or a Claude Code row from a node
    /// that does not say).
    var listedModes: [String]? {
        guard let list = capabilities?.permissionModes, list.count >= 2, !assistant, capabilities?.modes != true,
              capabilities?.modes != nil || !isClaude else { return nil }
        return list
    }
    /// The listed modes can be switched now (`POST …/modes`): it runs and takes messages.
    var canSwitchListedModes: Bool { canSend && status.isLive && listedModes != nil }
    /// Only the thinking effort changes from the phone, among `efforts` (the hub says so by listing them): a Codex
    /// thread driven through its app-server. Claude Code, the assistant and a runtime that declares `capabilities.modes`
    /// (such as Antigravity) change both, the rest neither.
    var setsEffortOnly: Bool { canSend && !assistant && !isClaude && !canChangeModes && !(efforts ?? []).isEmpty }
    /// The model this session runs, by the rule of the web's `sessionDisplayModel` (web/src/lib/session-models.ts): the one
    /// last asked for when the node says (`requestedModel`; "" is the launcher's default), never a gateway's echo in the
    /// replies; else what the replies name. Nil: unknown (an older node, an observed session before its first reply). The
    /// web helper also takes the browser's own launch value as a last fallback; the app has none to pass.
    var displayModel: String? {
        if let requestedModel { return requestedModel }
        return model.flatMap { $0.isEmpty ? nil : $0 }
    }

    /// The model a row, a tab, a card or an avatar names: `displayModel`, and for the launcher's default the model its
    /// replies name once they name one (as the web's pill does without the launcher's list). Nil: nothing to name, so
    /// the view shows what it shows for the launcher's default.
    var shownModel: String? {
        func named(_ s: String?) -> String? {
            s.map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }.flatMap { $0.isEmpty ? nil : $0 }
        }
        return named(displayModel) ?? named(model)
    }

    /// Who the user talks to in this session: "Claude", "Codex", "TRAE CLI", or what the hub calls a runtime's agent ("DSH",
    /// a Paseo provider's label such as "Grok"). Never the engine of several providers that runs it: a row that names
    /// only Paseo (no label of its own, or the node's "Paseo") names its provider by its launcher instead (#8144).
    var agentLabel: String {
        let family = resolvedFamily
        if family == .codex { return DriverDescriptorBuiltins.displayName(for: family) ?? "Codex" }
        if family == .traex { return DriverDescriptorBuiltins.displayName(for: family) ?? Self.traeCLIName }
        if family == .claude { return "Claude" }
        if family == .agy {
            if let hint = agentLabelHint?.trimmingCharacters(in: .whitespacesAndNewlines), !hint.isEmpty {
                return hint
            }
            return DriverDescriptorBuiltins.displayName(for: family) ?? "Antigravity"
        }
        if agent?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "antigravity-desktop" {
            if let hint = agentLabelHint?.trimmingCharacters(in: .whitespacesAndNewlines), !hint.isEmpty {
                return hint
            }
            return "Antigravity Desktop"
        }
        let namesOnlyEngine = Self.namesOnlyEngine(agent: agent, label: agentLabelHint)
        if let launcher, !launcher.isEmpty {
            if Self.providerEngines.contains(agent?.lowercased() ?? ""),
               DriverDescriptorBuiltins.traex.matchesIdentity(launcher),
               namesOnlyEngine || (agentLabelHint.map(Self.isTraeCLIName) ?? false) {
                return Self.traeCLIName
            }
            if namesOnlyEngine { return launcher }
        }
        return agentLabelHint ?? agent ?? "Claude"
    }
    /// The engines that run agents of several providers and report every agent that is neither Claude Code nor Codex
    /// under their own id (Paseo's Grok, Kimi, Cursor…: `agent` "paseo"). Their name says nothing about who answers.
    static let providerEngines: Set<String> = [MachineEngine.paseo.rawValue]
    /// `label` names only the engine that runs `agent`, not its provider: an engine of several providers with no label
    /// for it, or its own name, which the node puts on a row or a card that has none ("Paseo"). The session's provider
    /// (its launcher, `agentLabel`) is the better name then.
    static func namesOnlyEngine(agent: String?, label: String?) -> Bool {
        guard let agent, providerEngines.contains(agent.lowercased()) else { return false }
        let name = label?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return name.isEmpty || name.caseInsensitiveCompare(agent) == .orderedSame
    }
    /// Resume in Terminal (#5521): whether the chat's ⋯ offers to bring it back in a terminal on its computer
    /// (`TerminalResume`); `machine` is its computer.
    func terminalResume(on machine: Machine?) -> TerminalResume {
        guard !unlisted, !assistant, starting != true, status == .offline || status == .unknown else { return .hidden }
        let agentRow = (!hasSource || sourceKind == "codex_history") && (isClaude || isCodex || isTraex)
        if agentRow && agentSurface != "desktop" && machine?.engineHosts?.isEmpty == true { return .noEngine }
        return isStopped ? .available : .hidden
    }
    /// Whether sending from the chat composer should transparently resume this stopped Agent before delivering the
    /// message (#40706). Requires an online, trusted computer with a terminal engine (`terminalResume == .available`),
    /// a writable non-archived/non-deleted/non-guest/non-subagent row, and no executable takeover control taking
    /// precedence (`CodexTakeoverControl`).
    func canAutoResumeOnSend(on machine: Machine?, managerOffline: Bool = false, readOnly: Bool = false) -> Bool {
        guard !canSend, !assistant, !managerOffline, !readOnly else { return false }
        guard !isArchivedAgent, archived != true, deleted != true, guest != true, isSubagent != true else { return false }
        guard agentSurface != "desktop" else { return false }
        guard !(takeoverCapability?.isExecutable ?? false) else { return false }
        guard let machine, machine.online, machine.trust != "pending" else { return false }
        return terminalResume(on: machine) == .available
    }
    /// Whether this stopped Claude Code terminal session can save permission mode, model, or effort on `machine`
    /// for its next start (#28681). Mirrors `canAutoResumeOnSend`'s host, trust, terminal-engine, and read-only gates.
    func canEditStoppedModes(on machine: Machine?, managerOffline: Bool = false, readOnly: Bool = false) -> Bool {
        guard stoppedClaudeModes, !managerOffline, !readOnly else { return false }
        guard let machine, machine.online, machine.trust != "pending" else { return false }
        return terminalResume(on: machine) == .available
    }
    /// How to pick the conversation up again on the computer (offered only with a terminal, canTerminal: a runtime's
    /// sessions are picked up in the runtime's own UI).
    var resumeCommand: String {
        switch resolvedFamily {
        case .codex: "codex resume"
        case .traex: "traex resume"
        case .claude, .agy, .unknown: "claude --resume"
        }
    }
    /// `cd '<folder>' && claude --resume <id>`: the folder single-quoted, so a space, `;` or `$(…)` in it stays a path.
    /// Without a folder just the command: a bare `cd` would go home and resume in the wrong place.
    static func resumeLine(cwd: String?, command: String, id: String) -> String {
        guard let cwd, !cwd.isEmpty else { return "\(command) \(id)" }
        return "cd '" + cwd.replacingOccurrences(of: "'", with: #"'\''"#) + "' && \(command) \(id)"
    }

    enum CodingKeys: String, CodingKey {
        case queuedUnconfirmed = "queued_unconfirmed"
        case queuedRelayed = "queued_relayed"
        case withdrawnQueuedIDs = "withdrawn_queued_ids"
        case undelivered
        case listWaiting = "waiting", listBackgroundCount = "background_count", listRunningSubagents = "running_subagents", listRunningWorkflows = "running_workflows"
        case listBackgroundTasksCount = "background_tasks_count", listWorkflowProgress = "workflow_progress"
        case title, cwd, status, launcher, model, agent, effort, efforts, capabilities, attached
        case requestedModel = "requested_model"
        case reportedModels = "reported_models"
        case workspaceCWD = "workspace_cwd"
        case pendingEffort = "pending_effort", effortChangeFailed = "effort_change_failed"
        case hiddenByDirectory = "hidden_by_directory"
        case hiddenInAgents = "hidden_in_agents"
        case bot
        case serviceTier = "service_tier", serviceTiers = "service_tiers"
        case modelPick = "model_pick"
        case pendingSwitch = "pending_switch", engineHistory = "engine_history"
        case pendingModel = "pending_model"
        case canFork = "can_fork"
        case sourceKind = "source_kind", sourceThreadID = "source_thread_id", sourceInstanceID = "source_instance_id",
             parentThreadID = "parent_thread_id", readOnlyReason = "read_only_reason"
        case isSubagent = "is_subagent", agentIntroduced = "agent_introduced", parentSessionID = "parent_session_id", parentMachineID = "parent_machine_id", rootSessionID = "root_session_id"
        case askingParentSessionID = "asking_parent_session_id", foldedUnder = "folded_under", foldedUnderMachineID = "folded_under_machine_id", foldedAs = "folded_as"
        case a2aTaskID = "a2a_task_id", subagentOrigin = "subagent_origin"
        case children, startedAt = "started_at", foldedSide = "folded_side", parentAgentID = "parent_agent_id"
        case codexRoute = "codex_route", codexRouteNote = "codex_route_note"
        case agentLabelHint = "agent_label"
        case agentSurface = "agent_surface"
        case permissionMode = "permission_mode", pendingPermissionMode = "pending_permission_mode", bypassAvailable = "bypass_available", bypassPending = "bypass_pending"
        case contextTokens = "context_tokens", contextWindow = "context_window"
        case ultracode, ultracodeNote = "ultracode_note", ultracodePending = "ultracode_pending", ultracodeLostAt = "ultracode_lost_at"
        case repoRoot = "repo_root", worktree, branch
        case backgroundStalledSince = "background_stalled_since"
        case archiveSource = "archive_source"
        case machineID = "machine_id", executionMachineID = "execution_machine_id", sessionID = "session_id", paneID = "pane_id", tabID = "tab_id",
             workspaceID = "workspace_id", agentName = "agent_name", startedByPersona = "started_by_persona", assistant, archived, deleted, guest, switching, pendingInput = "pending_input", state, view,
             assistantSpace = "space",
             spaceKind = "space_kind", host, alsoOpenIn = "also_open_in", spaceID = "space_id", spaceName = "space_name", spaceRole = "space_role", spaceIndex = "space_index", parentSpaceID = "parent_space_id",
             slotID = "slot_id", slotName = "slot_name", slotIndex = "slot_index", paneIndex = "pane_index", seenAt = "seen_at", stateSince = "state_since", queued, background, loop, goal, subagents, workflows, ports,
             updatedAt = "updated_at", lastText = "last_text", asks, awaitsReply = "awaits_reply", backgroundWaiting = "background_waiting", backgroundWorking = "background_working", activity, activityAt = "activity_at", activitySummary = "activity_summary", activityOriginal = "activity_original", checklist = "plan", pendingInteractions = "pending_interactions", rev, suggestion, suggestionRisky = "suggestion_risky",
             starting, awaitingFirstMessage = "awaiting_first_message", startError = "start_error", startErrorCode = "start_error_code", startErrorArgs = "start_error_args", todo, quiet, hubGroup = "app_hub_group",
             attentionReason = "attention_reason", failureReason = "failure_reason",
             turnError = "turn_error", turnErrorKind = "turn_error_kind", turnErrorCode = "turn_error_code", turnErrorResetsAt = "turn_error_resets_at", turnErrorResumes = "turn_error_resumes", externalURL = "external_url", channels, origin, originRef = "origin_ref", openedBy = "opened_by", listedInAgents = "listed_in_agents", tags, compaction, work,
             runtime, runtimeFallback = "runtime_fallback", manager, modelFallback = "model_fallback", modelRestore = "model_restore"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        machineID = try c.decodeIfPresent(String.self, forKey: .machineID) ?? ""
        executionMachineID = Self.lenientText(c, .executionMachineID)
        sessionID = try c.decode(String.self, forKey: .sessionID)
        runtime = try c.decodeIfPresent(String.self, forKey: .runtime)
        runtimeFallback = try c.decodeIfPresent(String.self, forKey: .runtimeFallback)
        modelFallback = try c.decodeIfPresent(ModelRefusal.self, forKey: .modelFallback)
        modelRestore = try c.decodeIfPresent(ModelRestore.self, forKey: .modelRestore)
        manager = try c.decodeIfPresent(String.self, forKey: .manager)
        title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
        cwd = try c.decodeIfPresent(String.self, forKey: .cwd) ?? ""
        workspaceCWD = try c.decodeIfPresent(String.self, forKey: .workspaceCWD)
        let rawStatus = try c.decodeIfPresent(String.self, forKey: .status)
        status = rawStatus.flatMap(SessionStatus.init(rawValue:)) ?? .unknown
        wasInterrupted = rawStatus == "interrupted"
        paneID = try c.decodeIfPresent(String.self, forKey: .paneID)
        tabID = try c.decodeIfPresent(String.self, forKey: .tabID)
        workspaceID = try c.decodeIfPresent(String.self, forKey: .workspaceID)
        agentName = try c.decodeIfPresent(String.self, forKey: .agentName)
        agent = try c.decodeIfPresent(String.self, forKey: .agent)
        sourceKind = try c.decodeIfPresent(String.self, forKey: .sourceKind)
        sourceThreadID = try c.decodeIfPresent(String.self, forKey: .sourceThreadID)
        sourceInstanceID = try c.decodeIfPresent(String.self, forKey: .sourceInstanceID)
        parentThreadID = try c.decodeIfPresent(String.self, forKey: .parentThreadID)
        isSubagent = try c.decodeIfPresent(Bool.self, forKey: .isSubagent)
        agentIntroduced = try c.decodeIfPresent(Bool.self, forKey: .agentIntroduced)
        parentSessionID = try c.decodeIfPresent(String.self, forKey: .parentSessionID)
        parentMachineID = Self.lenientText(c, .parentMachineID)
        rootSessionID = try c.decodeIfPresent(String.self, forKey: .rootSessionID)
        askingParentSessionID = try c.decodeIfPresent(String.self, forKey: .askingParentSessionID)
        // The hierarchy's keys: an odd one never drops the session; an empty one names nothing (#7944).
        foldedUnder = Self.lenientText(c, .foldedUnder)
        foldedUnderMachineID = Self.lenientText(c, .foldedUnderMachineID)
        foldedAs = Self.lenientText(c, .foldedAs)
        foldedSide = Self.lenientText(c, .foldedSide)
        a2aTaskID = Self.lenientText(c, .a2aTaskID)
        subagentOrigin = Self.lenientText(c, .subagentOrigin)
        parentAgentID = Self.lenientText(c, .parentAgentID)
        // An odd rollup never drops the session. Omitted is none.
        children = c.decodeLossyIfPresent(SessionChildren.self, forKey: .children)
        startedAt = c.decodeLossyIfPresent(Date.self, forKey: .startedAt).flatMap { $0.isMeaningful ? $0 : nil }
        readOnlyReason = try c.decodeIfPresent(String.self, forKey: .readOnlyReason)
        capabilities = try c.decodeIfPresent(SessionCapabilities.self, forKey: .capabilities)
        attached = try c.decodeIfPresent(Bool.self, forKey: .attached)
        canFork = try c.decodeIfPresent(Bool.self, forKey: .canFork)
        codexRoute = try c.decodeIfPresent(String.self, forKey: .codexRoute)
        codexRouteNote = try c.decodeIfPresent(String.self, forKey: .codexRouteNote)
        agentLabelHint = try c.decodeIfPresent(String.self, forKey: .agentLabelHint)
        agentSurface = try c.decodeIfPresent(String.self, forKey: .agentSurface)
        launcher = try c.decodeIfPresent(String.self, forKey: .launcher)
        model = try c.decodeIfPresent(String.self, forKey: .model)
        // Another type reads as absent and never drops the session; "" stays: it names the launcher's default.
        requestedModel = c.decodeLossyIfPresent(String.self, forKey: .requestedModel)
        reportedModels = c.decodeLossyIfPresent([String: String].self, forKey: .reportedModels).flatMap { $0.isEmpty ? nil : $0 }
        permissionMode = try c.decodeIfPresent(String.self, forKey: .permissionMode)
        pendingPermissionMode = NonEmptyString.normalize(Self.lenientText(c, .pendingPermissionMode))
        bypassAvailable = c.decodeLossy(Bool.self, forKey: .bypassAvailable, default: false)
        bypassPending = c.decodeLossy(Bool.self, forKey: .bypassPending, default: false)
        effort = try c.decodeIfPresent(String.self, forKey: .effort)
        pendingEffort = try c.decodeIfPresent(String.self, forKey: .pendingEffort)
        effortChangeFailed = try c.decodeIfPresent(Bool.self, forKey: .effortChangeFailed)
        efforts = try c.decodeIfPresent([String].self, forKey: .efforts)
        serviceTier = try c.decodeIfPresent(String.self, forKey: .serviceTier)
        serviceTiers = try c.decodeIfPresent([SessionServiceTier].self, forKey: .serviceTiers)
        // The conversation's own pick (#5033): an odd one never drops the session, which then follows its default.
        modelPick = c.decodeLossyIfPresent(ModelPick.self, forKey: .modelPick)
        pendingSwitch = c.decodeLossyIfPresent(AgentPendingSwitchFields.self, forKey: .pendingSwitch)
        pendingModel = c.decodeLossyIfPresent(QueuedModel.self, forKey: .pendingModel) // an odd one never drops the session
        engineHistory = c.decodeLossyIfPresent([AgentEngineLegFields].self, forKey: .engineHistory).flatMap { $0.isEmpty ? nil : $0 }
        contextTokens = c.decodeLossyIfPresent(Int.self, forKey: .contextTokens) // an odd one never drops the session
        contextWindow = c.decodeLossyIfPresent(Int.self, forKey: .contextWindow)
        // An odd ultracode field never drops the session; omitted is unknown (an older hub or node), not off.
        ultracode = c.decodeLossyIfPresent(Bool.self, forKey: .ultracode)
        ultracodeNote = c.decodeLossyIfPresent(String.self, forKey: .ultracodeNote).flatMap { $0.isEmpty ? nil : $0 }
        ultracodePending = c.decodeLossy(Bool.self, forKey: .ultracodePending, default: false)
        ultracodeLostAt = c.decodeLossyIfPresent(Date.self, forKey: .ultracodeLostAt).flatMap { $0.isMeaningful ? $0 : nil }
        startedByPersona = try c.decodeIfPresent(Bool.self, forKey: .startedByPersona) ?? false
        assistant = try c.decodeIfPresent(Bool.self, forKey: .assistant) ?? false
        archived = try c.decodeIfPresent(Bool.self, forKey: .archived)
        archiveSource = try c.decodeIfPresent(AgentArchiveSource.self, forKey: .archiveSource)
        deleted = try c.decodeIfPresent(Bool.self, forKey: .deleted)
        guest = c.decodeLossyIfPresent(Bool.self, forKey: .guest)
        switching = c.decodeLossyIfPresent(Bool.self, forKey: .switching)
        pendingInput = c.decodeLossyIfPresent(Bool.self, forKey: .pendingInput)
        hiddenByDirectory = try c.decodeIfPresent(Bool.self, forKey: .hiddenByDirectory)
        hiddenInAgents = try c.decodeIfPresent(Bool.self, forKey: .hiddenInAgents)
        // A bot's identity (#42034): missing, null or unreadable values read as none and never drop the session.
        bot = c.decodeLossyIfPresent(SessionBot.self, forKey: .bot)
        assistantSpace = try c.decodeIfPresent(String.self, forKey: .assistantSpace).flatMap { $0.isEmpty ? nil : $0 }
        spaceKind = try c.decodeIfPresent(String.self, forKey: .spaceKind)
        host = try c.decodeIfPresent(String.self, forKey: .host)
        alsoOpenIn = c.decodeLossyIfPresent([String].self, forKey: .alsoOpenIn).flatMap { $0.isEmpty ? nil : $0 }
        spaceID = try c.decodeIfPresent(String.self, forKey: .spaceID)
        spaceName = try c.decodeIfPresent(String.self, forKey: .spaceName)
        spaceRole = try c.decodeIfPresent(String.self, forKey: .spaceRole)
        spaceIndex = try c.decodeIfPresent(Int.self, forKey: .spaceIndex)
        parentSpaceID = try c.decodeIfPresent(String.self, forKey: .parentSpaceID)
        slotID = try c.decodeIfPresent(String.self, forKey: .slotID)
        slotName = try c.decodeIfPresent(String.self, forKey: .slotName)
        slotIndex = try c.decodeIfPresent(Int.self, forKey: .slotIndex)
        paneIndex = try c.decodeIfPresent(Int.self, forKey: .paneIndex)
        repoRoot = try c.decodeIfPresent(String.self, forKey: .repoRoot)
        worktree = try c.decodeIfPresent(String.self, forKey: .worktree)
        branch = try c.decodeIfPresent(String.self, forKey: .branch)
        seenAt = try c.decodeIfPresent(Date.self, forKey: .seenAt)
        stateSince = try c.decodeIfPresent(Date.self, forKey: .stateSince)
        queued = try c.decodeIfPresent([String].self, forKey: .queued)
        queuedUnconfirmed = c.decodeLossyIfPresent([Int].self, forKey: .queuedUnconfirmed).flatMap { $0.isEmpty ? nil : $0 }
        queuedRelayed = try c.decodeIfPresent(Int.self, forKey: .queuedRelayed)
        withdrawnQueuedIDs = c.decodeLossyIfPresent([String].self, forKey: .withdrawnQueuedIDs)
        undelivered = c.decodeLossyIfPresent([UndeliveredMessage].self, forKey: .undelivered) // a malformed one never hides the row
        background = try c.decodeIfPresent([BackgroundTask].self, forKey: .background)
        listWaiting = try c.decodeIfPresent(Bool.self, forKey: .listWaiting)
        listBackgroundCount = try c.decodeIfPresent(Int.self, forKey: .listBackgroundCount)
        listRunningSubagents = try c.decodeIfPresent(Int.self, forKey: .listRunningSubagents)
        listRunningWorkflows = try c.decodeIfPresent(Int.self, forKey: .listRunningWorkflows)
        listBackgroundTasksCount = try c.decodeIfPresent(Int.self, forKey: .listBackgroundTasksCount)
        listWorkflowProgress = c.decodeLossyIfPresent(WorkflowRun.self, forKey: .listWorkflowProgress)
        loop = try c.decodeIfPresent(LoopInfo.self, forKey: .loop)
        goal = try c.decodeIfPresent(GoalInfo.self, forKey: .goal)
        subagents = try c.decodeIfPresent([Subagent].self, forKey: .subagents)
        // An odd workflow (or a shape this app does not know) never drops the session.
        workflows = c.decodeLossyIfPresent([Lossy<WorkflowRun>].self, forKey: .workflows)?.compactMap(\.value)
        ports = try c.decodeIfPresent([ListeningPort].self, forKey: .ports)
        state = try c.decodeIfPresent(AgentState.self, forKey: .state) ?? AgentState(status: status)
        // An odd view never drops the session: the row falls back to `AgentViewFallback`.
        view = c.decodeLossyIfPresent(AgentView.self, forKey: .view)
        updatedAt = try c.decodeIfPresent(Date.self, forKey: .updatedAt)
        lastText = try c.decodeIfPresent(String.self, forKey: .lastText)
        asks = c.decodeLossyIfPresent(String.self, forKey: .asks) // an odd one never drops the session
        awaitsReply = c.decodeLossy(Bool.self, forKey: .awaitsReply, default: false)
        backgroundWaiting = c.decodeLossy(Bool.self, forKey: .backgroundWaiting, default: false)
        backgroundWorking = c.decodeLossy(Bool.self, forKey: .backgroundWorking, default: false)
        backgroundStalledSince = c.decodeLossyIfPresent(Date.self, forKey: .backgroundStalledSince).flatMap { $0.isMeaningful ? $0 : nil }
        activity = try c.decodeIfPresent(String.self, forKey: .activity)
        activityAt = try c.decodeIfPresent(Date.self, forKey: .activityAt)
        // odd values never drop the session: the row keeps its older line
        activitySummary = c.decodeLossyIfPresent(String.self, forKey: .activitySummary)
        activityOriginal = c.decodeLossyIfPresent(String.self, forKey: .activityOriginal)
        checklist = c.decodeLossyIfPresent(SessionChecklist.self, forKey: .checklist)
        pendingInteractions = try c.decodeIfPresent(Int.self, forKey: .pendingInteractions) ?? 0
        rev = try c.decodeIfPresent(Int64.self, forKey: .rev)
        suggestion = try c.decodeIfPresent(String.self, forKey: .suggestion)
        suggestionRisky = c.decodeLossy(Bool.self, forKey: .suggestionRisky, default: false)
        starting = try c.decodeIfPresent(Bool.self, forKey: .starting)
        awaitingFirstMessage = try c.decodeIfPresent(Bool.self, forKey: .awaitingFirstMessage)
        startError = try c.decodeIfPresent(String.self, forKey: .startError)
        startErrorCode = c.decodeLossyIfPresent(String.self, forKey: .startErrorCode)
        startErrorArgs = c.decodeLossyIfPresent([String: String].self, forKey: .startErrorArgs)
        todo = try c.decodeIfPresent(SessionTodoRef.self, forKey: .todo)
        quiet = try c.decodeIfPresent(Bool.self, forKey: .quiet) ?? false
        attentionReason = try c.decodeIfPresent(String.self, forKey: .attentionReason)
        failureReason = try c.decodeIfPresent(String.self, forKey: .failureReason)
        turnError = try c.decodeIfPresent(String.self, forKey: .turnError)
        turnErrorKind = try c.decodeIfPresent(String.self, forKey: .turnErrorKind)
        turnErrorCode = try c.decodeIfPresent(String.self, forKey: .turnErrorCode)
        turnErrorResetsAt = c.decodeLossyIfPresent(Date.self, forKey: .turnErrorResetsAt)
        turnErrorResumes = c.decodeLossyIfPresent(Bool.self, forKey: .turnErrorResumes)
        externalURL = try c.decodeIfPresent(String.self, forKey: .externalURL)
        channels = try c.decodeIfPresent([String].self, forKey: .channels)
        origin = try c.decodeIfPresent(String.self, forKey: .origin)
        openedBy = try c.decodeIfPresent(String.self, forKey: .openedBy)
        listedInAgents = c.decodeLossyIfPresent(Bool.self, forKey: .listedInAgents) // an odd one never drops the session
        tags = c.decodeLossyIfPresent([String].self, forKey: .tags) // an odd one never drops the session
        originRef = c.decodeLossyIfPresent(String.self, forKey: .originRef) // an odd one never drops the session
        compaction = c.decodeLossyIfPresent(CompactionRun.self, forKey: .compaction) // an odd one never drops the session
        work = c.decodeLossyIfPresent(WorkState.self, forKey: .work) // an odd one never drops the session
        hubGroup = try c.decodeIfPresent(String.self, forKey: .hubGroup)
    }

    /// A text key a newer hub added: another type reads as none, and so does an empty one.
    private static func lenientText(_ c: KeyedDecodingContainer<CodingKeys>, _ key: CodingKeys) -> String? {
        c.decodeLossyIfPresent(String.self, forKey: key).flatMap { $0.isEmpty ? nil : $0 }
    }
}

/// What Orca bot an Agent session belongs to (`Session.bot`, #42034): Orca's bot id, its name, and whether this
/// session is the bot's open Home Chat (`home`). Absent on every other session and from older hubs.
/// A reference, so `Session` stays lean on Debug stacks (`MainPagesStackTests`).
nonisolated final class SessionBot: Codable, Hashable, Sendable {
    let id: String
    let name: String
    let home: Bool

    enum CodingKeys: String, CodingKey { case id, name, home }

    init(id: String = "", name: String = "", home: Bool = false) {
        self.id = id
        self.name = name
        self.home = home
    }

    convenience init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let id = (try c.decodeIfPresent(String.self, forKey: .id))?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let name = (try c.decodeIfPresent(String.self, forKey: .name))?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let home = try c.decodeIfPresent(Bool.self, forKey: .home) ?? false
        guard !id.isEmpty || !name.isEmpty || home else {
            throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "empty session bot"))
        }
        self.init(id: id, name: name, home: home)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(id, forKey: .id)
        try c.encode(name, forKey: .name)
        try c.encode(home, forKey: .home)
    }

    static func == (lhs: SessionBot, rhs: SessionBot) -> Bool {
        lhs === rhs || (lhs.id == rhs.id && lhs.name == rhs.name && lhs.home == rhs.home)
    }

    func hash(into hasher: inout Hasher) {
        hasher.combine(id)
        hasher.combine(name)
        hasher.combine(home)
    }
}

/// An Agent's own task list (`Session.plan`, docs/integrations/agent-goal.md "Plan"): done of total, the item in progress
/// and, from newer nodes, the items themselves (at most 12, each a line). An item's status this app does not know reads
/// as pending.
nonisolated struct SessionChecklist: Codable, Hashable, Sendable {
    nonisolated struct Item: Codable, Hashable, Sendable {
        enum Status: String, Codable, Sendable { case pending, inProgress = "in_progress", done, skipped, failed }
        var text: String
        var status: Status

        init(text: String, status: Status) {
            self.text = text
            self.status = status
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            text = c.decodeLossy(String.self, forKey: .text, default: "")
            status = c.decodeLossy(Status.self, forKey: .status, default: .pending)
        }
    }

    var done: Int?
    var total: Int?
    var current: String?
    var items: [Item]?

    init(done: Int? = nil, total: Int? = nil, current: String? = nil, items: [Item]? = nil) {
        self.done = done
        self.total = total
        self.current = current
        self.items = items
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        done = c.decodeLossyIfPresent(Int.self, forKey: .done)
        total = c.decodeLossyIfPresent(Int.self, forKey: .total)
        current = c.decodeLossyIfPresent(String.self, forKey: .current)
        items = c.decodeLossyIfPresent([Item].self, forKey: .items)?.filter { !$0.text.isEmpty }
    }

    enum CodingKeys: String, CodingKey { case done, total, current, items }
}

/// One running background task or monitor holding a kept queued message back (`proto.BlockingBackgroundTask`, #25181).
nonisolated struct BlockingBackgroundTask: Codable, Hashable, Sendable {
    var description: String
    var startedAt: Date? = nil

    private enum CodingKeys: String, CodingKey {
        case description
        case startedAt = "started_at"
    }

    init(description: String, startedAt: Date? = nil) {
        self.description = description
        self.startedAt = startedAt
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        description = c.decodeLossy(String.self, forKey: .description, default: "")
        if let raw = c.decodeLossyIfPresent(String.self, forKey: .startedAt) {
            let parsed = JSON.parseDate(raw)
            startedAt = parsed.flatMap { $0.timeIntervalSince1970 > 0 ? $0 : nil }
        } else {
            let parsed = c.decodeLossyIfPresent(Date.self, forKey: .startedAt)
            startedAt = parsed.flatMap { $0.timeIntervalSince1970 > 0 ? $0 : nil }
        }
    }
}

/// One of `Session.undelivered`: the owner's message the assistant keeps after it could not go in (#10194).
nonisolated struct UndeliveredMessage: Codable, Hashable, Sendable, Identifiable {
    /// Its client_msg_id.
    var id: String
    var text: String
    /// How many pictures it carries.
    var images: Int? = nil
    var at: Date
    /// `waiting`: sent again by itself; `failed`: it gave up (Retry / Delete).
    var state: String
    var attempts: Int? = nil
    var nextAt: Date? = nil
    var error: String? = nil
    var deleteOnly: Bool? = nil
    /// True when waiting behind active conversation work (busy, compacting, or earlier queued messages).
    var queued: Bool? = nil
    /// An Agent message held by its computer's manager. Its error is the complete status line.
    var computer: String? = nil
    /// Logical delivery-queue reason (`proto.UndeliveredReason`), kept separate from `blocker`.
    var reason: String? = nil
    /// Specific non-turn condition holding a queued kept message back (such as `background_tasks`, #25181).
    var blocker: String? = nil
    /// Running background tasks or monitors holding this message back while `blocker == "background_tasks"`.
    var backgroundTasks: [BlockingBackgroundTask]? = nil
    /// Total count of blocking background tasks or monitors while `blocker == "background_tasks"`.
    var backgroundTasksCount: Int? = nil

    static let agentHoldFeature = "agent_message_hold"
    static let backgroundTasksBlocker = "background_tasks"
    /// The `reason`s of a message that goes in by itself, with nothing in doubt: the conversation is still moving to
    /// another connection, or the message is next in its queue.
    static let queuedReasons: Set<String> = ["switch_pending", "queued"]
    static let maxBackgroundTasksListed = 3

    init(
        id: String,
        text: String,
        images: Int? = nil,
        at: Date,
        state: String,
        attempts: Int? = nil,
        nextAt: Date? = nil,
        error: String? = nil,
        deleteOnly: Bool? = nil,
        queued: Bool? = nil,
        computer: String? = nil,
        reason: String? = nil,
        blocker: String? = nil,
        backgroundTasks: [BlockingBackgroundTask]? = nil,
        backgroundTasksCount: Int? = nil
    ) {
        self.id = id
        self.text = text
        self.images = images
        self.at = at
        self.state = state
        self.attempts = attempts
        self.nextAt = nextAt
        self.error = error
        self.deleteOnly = deleteOnly
        self.queued = queued
        self.computer = computer
        self.reason = reason
        self.blocker = blocker
        self.backgroundTasks = backgroundTasks
        self.backgroundTasksCount = backgroundTasksCount
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        text = try c.decode(String.self, forKey: .text)
        images = c.decodeLossyIfPresent(Int.self, forKey: .images)
        at = c.decodeLossy(Date.self, forKey: .at, default: .distantPast)
        state = try c.decode(String.self, forKey: .state)
        attempts = c.decodeLossyIfPresent(Int.self, forKey: .attempts)
        nextAt = c.decodeLossyIfPresent(Date.self, forKey: .nextAt)
        error = c.decodeLossyIfPresent(String.self, forKey: .error)
        deleteOnly = c.decodeLossyIfPresent(Bool.self, forKey: .deleteOnly)
        queued = c.decodeLossyIfPresent(Bool.self, forKey: .queued)
        computer = c.decodeLossyIfPresent(String.self, forKey: .computer)
        reason = c.decodeLossyIfPresent(String.self, forKey: .reason)
        blocker = c.decodeLossyIfPresent(String.self, forKey: .blocker)
        backgroundTasks = c.decodeLossyIfPresent([Lossy<BlockingBackgroundTask>].self, forKey: .backgroundTasks)?.compactMap(\.value)
        backgroundTasksCount = c.decodeLossyIfPresent(Int.self, forKey: .backgroundTasksCount)
    }

    var heldForComputer: Bool { computer?.isEmpty == false }
    var heldStatus: String? {
        guard heldForComputer else { return nil }
        if let error, !error.isEmpty { return error }
        return gaveUp ? String(localized: "Delivery status unknown") : String(localized: "Waiting to send")
    }

    /// The hub's names (`proto.UndeliveredMessage`): one enum, #10775 (`delete_only`), #10440 (`next_at`), #25181 (`blocker`, `background_tasks`, `background_tasks_count`).
    private enum CodingKeys: String, CodingKey {
        case id, text, images, at, state, attempts, error, queued, computer, reason, blocker
        case nextAt = "next_at", deleteOnly = "delete_only"
        case backgroundTasks = "background_tasks", backgroundTasksCount = "background_tasks_count"
    }

    var gaveUp: Bool { state == "failed" }
    var isQueued: Bool { (queued == true || reason.map(Self.queuedReasons.contains) == true) && !gaveUp }
    var canRetry: Bool { gaveUp && deleteOnly != true }

    /// True when this waiting assistant message is blocked only by running background tasks or monitors (#25101).
    var isBackgroundBlocked: Bool {
        state == "waiting"
            && (reason?.isEmpty ?? true)
            && !heldForComputer
            && blocker == Self.backgroundTasksBlocker
    }

    /// Total number of blocking background tasks reported on this message (0 when none reported).
    var blockingBackgroundTaskCount: Int {
        max(backgroundTasksCount ?? 0, backgroundTasks?.count ?? 0)
    }

    /// True when at least one blocking background task carries a start time whose running duration refreshes live.
    var hasBlockingTaskStartTimes: Bool {
        (backgroundTasks ?? []).contains { $0.startedAt != nil }
    }

    /// One formatted blocking task row for display in the composer banner and queued bubble.
    nonisolated struct BlockingTaskDisplay: Hashable, Sendable {
        var title: String
        var runningText: String?
        var inlineText: String
    }

    /// Formats a running background task duration (`<1 min`, `N min`, `H hr`, `H hr M min`).
    static func backgroundTaskDuration(_ interval: TimeInterval) -> String {
        let seconds = max(0, Int(interval))
        if seconds < 60 { return String(localized: "<1 min [Undelivered Background]") }
        let mins = seconds / 60
        if mins < 60 { return String(localized: "\(mins) min [Undelivered Background]") }
        let hours = mins / 60
        let rem = mins % 60
        if rem == 0 { return String(localized: "\(hours) hr [Undelivered Background]") }
        return String(localized: "\(hours) hr \(rem) min [Undelivered Background]")
    }

    /// Localized "+N more" suffix when more than `maxBackgroundTasksListed` background tasks are running.
    static func backgroundTasksOverflowText(_ count: Int) -> String {
        String(localized: "+\(count) more [Undelivered Background]")
    }

    /// Structured task rows (up to `maxBackgroundTasksListed`) and remaining overflow count.
    func backgroundTaskDisplayItems(now: Date = .now) -> (rows: [BlockingTaskDisplay], overflowCount: Int) {
        let tasks = backgroundTasks ?? []
        let shown = tasks.prefix(Self.maxBackgroundTasksListed)
        let rows: [BlockingTaskDisplay] = shown.map { task in
            let trimmed = task.description.trimmingCharacters(in: .whitespacesAndNewlines)
            let title = trimmed.isEmpty ? String(localized: "background task [Undelivered Background]") : trimmed
            if let startedAt = task.startedAt {
                let duration = Self.backgroundTaskDuration(now.timeIntervalSince(startedAt))
                return BlockingTaskDisplay(
                    title: title,
                    runningText: String(localized: "running \(duration) [Undelivered Background]"),
                    inlineText: String(localized: "\(title), running \(duration) [Undelivered Background]")
                )
            }
            return BlockingTaskDisplay(title: title, runningText: nil, inlineText: title)
        }
        let overflow = max(0, blockingBackgroundTaskCount - rows.count)
        return (rows, overflow)
    }

    /// Headline shown at the top of the composer banner.
    func backgroundBlockerHeadline() -> String {
        let total = blockingBackgroundTaskCount
        if total == 1 {
            return String(localized: "Waiting for 1 background task [Undelivered Background]")
        }
        if total > 1 {
            return String(localized: "Waiting for \(total) background tasks [Undelivered Background]")
        }
        if let error, !error.isEmpty { return error }
        return String(localized: "Waiting for background tasks — will send when they end [Undelivered Background]")
    }

    /// Reassurance footer shown in the composer banner when a count is present.
    func backgroundBlockerFooter() -> String? {
        let total = blockingBackgroundTaskCount
        guard total > 0 else { return nil }
        if total == 1 {
            return String(localized: "Your message will be sent automatically when it ends. [Undelivered Background]")
        }
        return String(localized: "Your message will be sent automatically when they end. [Undelivered Background]")
    }

    /// Complete single-line/multi-line summary shown under queued bubbles and in accessibility labels.
    func backgroundBlockerLine(now: Date = .now) -> String {
        let total = blockingBackgroundTaskCount
        if total > 0 {
            let items = backgroundTaskDisplayItems(now: now)
            if !items.rows.isEmpty {
                var parts = items.rows.map(\.inlineText)
                if items.overflowCount > 0 {
                    parts.append(Self.backgroundTasksOverflowText(items.overflowCount))
                }
                let sep = String(localized: "undelivered.background.separator", defaultValue: "; ", comment: "Separator between blocking background tasks")
                let joined = parts.joined(separator: sep)
                if total == 1 {
                    return String(localized: "Waiting for 1 background task: \(joined) — will send when it ends [Undelivered Background]")
                }
                return String(localized: "Waiting for \(total) background tasks: \(joined) — will send when they end [Undelivered Background]")
            }
            if total == 1 {
                return String(localized: "Waiting for 1 background task — will send when it ends [Undelivered Background]")
            }
            return String(localized: "Waiting for \(total) background tasks — will send when they end [Undelivered Background]")
        }
        if let error, !error.isEmpty { return error }
        return String(localized: "Waiting for background tasks — will send when they end [Undelivered Background]")
    }

    /// First kept message blocked by running background tasks, for the composer banner.
    static func backgroundBlockedMessage(in list: [UndeliveredMessage]) -> UndeliveredMessage? {
        list.first(where: \.isBackgroundBlocked)
    }

    /// Plain-language refusal reason for `POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/stop-background-and-send`.
    static func stopBackgroundTasksRefusalMessage(for error: Error, hasPendingQuestion: Bool = false) -> String {
        guard let api = error as? APIError else {
            return error.localizedDescription
        }
        let code = api.code?.lowercased() ?? ""
        let reason = api.fields["reason"]?.lowercased() ?? ""
        let lowerMessage = api.message.lowercased()

        if code == "dialog_open"
            || reason == "pending_question" || reason == "pending_ask" || reason == "question" || reason == "dialog_open" {
            return String(localized: "Answer the pending question in this conversation before stopping background tasks. [Undelivered Background]")
        }
        if code == "compacting" || code == "conversation_compacting"
            || (code == "conversation_busy" && reason == "compacting")
            || reason == "compacting" {
            return String(localized: "This conversation is compacting its context. Wait for compaction to finish before stopping background tasks. [Undelivered Background]")
        }
        if code == "conversation_busy" && reason == "turn" {
            if hasPendingQuestion {
                return String(localized: "Answer the pending question in this conversation before stopping background tasks. [Undelivered Background]")
            }
            return String(localized: "This conversation is currently replying. Wait for the current reply to finish before stopping background tasks. [Undelivered Background]")
        }
        if code == "node_outdated" || code == "unknown_method" || code == "method_not_found" || code == "unsupported"
            || lowerMessage.contains("unknown method")
            || lowerMessage.contains("update persona link")
            || api.status == 405 {
            return String(localized: "Update Persona Link on this computer to stop background tasks from here. [Undelivered Background]")
        }
        if code == "conversation_busy" || code == "busy" {
            if let userMessage = api.userMessage, !userMessage.isEmpty { return userMessage }
            if !api.message.isEmpty { return api.message }
            return String(localized: "This conversation is currently busy. Wait for the current work to finish before stopping background tasks. [Undelivered Background]")
        }
        if let desc = api.errorDescription, !desc.isEmpty { return desc }
        return api.message
    }

    /// The row's kept messages to draw: not one the transcript has (`landed`: its items' client_msg_ids) nor one this
    /// phone still draws as sending or arriving (`drawn`: those bubbles' ids), compared case-insensitively. The row can
    /// come before the send's answer, or lag behind the transcript's line (web `shownUndelivered`).
    static func shown(_ list: [UndeliveredMessage]?, landed: [String], drawn: [String]) -> [UndeliveredMessage] {
        guard let list, !list.isEmpty else { return [] }
        let skip = Set((landed + drawn).map { $0.lowercased() })
        return list.filter { !skip.contains($0.id.lowercased()) }
    }
}

/// The session triage's switches (`GET / PUT /api/v1/agents/triage`, docs/assistant/agent-work.md「Switches」): the triage itself, then
/// what it may do, each only while it is on. A switch the hub leaves out is off, apart from `replyReminder`.
nonisolated struct TriageSwitches: Codable, Hashable, Sendable {
    var enabled = false
    /// Waits for the user's decision become Needs You cards.
    var decide = false
    /// Continue after a passing model API error.
    var autoContinue = false
    /// Wakes the agent to check on a deploy, CI or another agent.
    var wake = false
    /// Remind When Seen, Unanswered (#5096): one push when an agent asked the user something, they looked and did not answer for a while.
    /// Rules only (no model), so it is apart from the triage and on when the hub leaves it out.
    var replyReminder = true
    /// After how many minutes since the user looked (the hub's default, 30, when nil). Not changed here: sent back
    /// as it came so a PUT keeps it.
    var replyReminderMinutes: Int? = nil
    /// The hub's wait when it names none (or 0): 30 minutes.
    static let defaultReplyReminderMinutes = 30
    /// After how many minutes since the user looked the hub reminds (what Settings › Session Triage says).
    var replyReminderAfter: Int { replyReminderMinutes.flatMap { $0 > 0 ? $0 : nil } ?? Self.defaultReplyReminderMinutes }
    /// Ask for a Closeout (#3612): hold a stop once when a turn that did work ends without one. Nil from a hub that
    /// does not know it: Settings shows no switch then, and a PUT leaves it out, so the hub keeps its value.
    var closeout: Bool? = nil
    /// The switch as Settings flips it (off while the hub names none).
    var asksCloseout: Bool {
        get { closeout ?? false }
        set { closeout = newValue }
    }
    /// Ask for the Status Afterwards (#3616): ask once for the status of an unsupervised agent that stopped after work
    /// without a closeout or a clear finish. The same missing-field rule as `closeout`, independently of that switch.
    var closeoutAsk: Bool? = nil
    var asksForStatusAfterwards: Bool {
        get { closeoutAsk ?? false }
        set { closeoutAsk = newValue }
    }

    enum CodingKeys: String, CodingKey {
        case enabled, decide, wake, closeout
        case autoContinue = "auto_continue"
        case closeoutAsk = "closeout_ask"
        case replyReminder = "reply_reminder", replyReminderMinutes = "reply_reminder_minutes"
    }

    init(enabled: Bool = false, decide: Bool = false, autoContinue: Bool = false, wake: Bool = false,
         replyReminder: Bool = true, replyReminderMinutes: Int? = nil, closeout: Bool? = nil, closeoutAsk: Bool? = nil) {
        self.enabled = enabled
        self.decide = decide
        self.autoContinue = autoContinue
        self.wake = wake
        self.replyReminder = replyReminder
        self.replyReminderMinutes = replyReminderMinutes
        self.closeout = closeout
        self.closeoutAsk = closeoutAsk
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        enabled = try c.decodeIfPresent(Bool.self, forKey: .enabled) ?? false
        decide = try c.decodeIfPresent(Bool.self, forKey: .decide) ?? false
        autoContinue = try c.decodeIfPresent(Bool.self, forKey: .autoContinue) ?? false
        wake = try c.decodeIfPresent(Bool.self, forKey: .wake) ?? false
        replyReminder = c.decodeLossy(Bool.self, forKey: .replyReminder, default: true)
        replyReminderMinutes = c.decodeLossyIfPresent(Int.self, forKey: .replyReminderMinutes)
        closeout = c.decodeLossyIfPresent(Bool.self, forKey: .closeout)
        closeoutAsk = c.decodeLossyIfPresent(Bool.self, forKey: .closeoutAsk)
    }
}

/// The agent a blocked session waits for (`work.agent`).
nonisolated struct WorkAgent: Codable, Hashable, Sendable {
    var machineID: String
    var sessionID: String
    var label: String? = nil

    enum CodingKeys: String, CodingKey {
        case label
        case machineID = "machine_id", sessionID = "session_id"
    }
}

/// A TCP port an agent's processes listen on (docs/operations/ports.md).
nonisolated struct ListeningPort: Codable, Identifiable, Hashable, Sendable {
    var port: Int
    var addr: String?
    var pid: Int?
    var process: String?
    /// The <title> of its page.
    var title: String?

    var id: Int { port }
}

/// An agent a session launched (the Agent tool), with its own transcript under the session id "<parent>@<id>".
nonisolated struct Subagent: Codable, Identifiable, Hashable, Sendable {
    var id: String
    var sessionID: String
    var type: String?
    var description: String?
    var toolUseID: String?
    var running: Bool
    /// The subagent that launched it; nil when the session did. One not in the list: shown at the top level.
    var parentID: String?
    /// A fork of its launcher's conversation.
    var fork: Bool?
    var background: Bool?
    var startedAt: Date?
    var updatedAt: Date?
    var lastText: String?
    /// How many tool calls it made, and its latest one (what it is doing while it runs); nil from older hubs (#5602).
    var steps: Int?
    var lastTool: LastTool?

    /// A subagent's latest tool call.
    nonisolated struct LastTool: Codable, Hashable, Sendable {
        var id: String?
        var name: String?
        /// What it does, in a few words ("running the tests").
        var summary: String?
    }

    var title: String { (description?.isEmpty == false ? description : nil) ?? type ?? String(localized: "Subagent [Task Note Row 70da69]") }

    enum CodingKeys: String, CodingKey {
        case id, type, description, running, fork, background, steps
        case sessionID = "session_id", toolUseID = "tool_use_id", parentID = "parent_id", startedAt = "started_at",
             updatedAt = "updated_at", lastText = "last_text", lastTool = "last_tool"
    }
}

nonisolated extension Subagent {
    /// Whether it runs, as the chat's own lines tell it (#5602, the web's rule; Claude Desktop goes by the call's result
    /// too): one its session waits on is over once its Agent call's result is in, whatever the hub's list says (that
    /// list goes by when its transcript was last written, and one dropped from it kept its last word: Running for ever);
    /// with no result yet it runs while its session is at work or the list says it does. One sent to the background (its
    /// result is the launch receipt) is the list's word until it reported back (a notice for its call). A call not in the
    /// loaded lines: the list's word.
    func running(in tasks: TaskIndex, sessionWorks: Bool = false) -> Bool {
        guard let call = toolUseID else { return running }
        if let status = tasks.agentStatuses[call] { return !SubagentDelivery.isTerminal(status) }
        if tasks.started.contains(call) { return running && !tasks.notes[call, default: []].contains { $0.status != "event" } }
        if tasks.answered.contains(call) { return false }
        return running || (sessionWorks && tasks.asked.contains(call))
    }

    /// The same with `running` as the chat's lines tell it.
    func shown(in tasks: TaskIndex, sessionWorks: Bool = false) -> Subagent {
        var a = self
        a.running = running(in: tasks, sessionWorks: sessionWorks)
        return a
    }

    /// A line of `tree(_:)`: the subagent and how deep it sits (0: the session launched it, or its launcher is not
    /// listed; 1: a subagent did; …).
    struct TreeRow: Hashable, Sendable {
        var agent: Subagent
        var depth: Int
    }

    /// Every subagent by who launched whom (`parentID`), flattened for a list: each right under its launcher, one level
    /// deeper; one whose launcher is not listed (it ended before the node's one-day cutoff) at the top level. Within a
    /// level running ones first, then the newest first (as the node lists them; web `subagentTree`).
    static func tree(_ all: [Subagent]) -> [TreeRow] {
        let listed = Set(all.map(\.id))
        let ordered = all.enumerated().sorted { a, b in
            if a.element.running != b.element.running { return a.element.running }
            let x = a.element.startedAt ?? .distantPast, y = b.element.startedAt ?? .distantPast
            return x != y ? x > y : a.offset < b.offset
        }.map(\.element)
        var kids: [String: [Subagent]] = [:]
        for a in ordered {
            let p = a.parentID.flatMap { $0 != a.id && listed.contains($0) ? $0 : nil } ?? ""
            kids[p, default: []].append(a)
        }
        var out: [TreeRow] = []
        var placed: Set<String> = []
        func place(_ a: Subagent, depth: Int) {
            guard placed.insert(a.id).inserted else { return }
            out.append(TreeRow(agent: a, depth: depth))
            for k in kids[a.id] ?? [] { place(k, depth: depth + 1) }
        }
        for a in kids[""] ?? [] { place(a, depth: 0) }
        // Launchers naming each other (only a runtime could write that) are reached from nowhere: list them at the top.
        for a in ordered { place(a, depth: 0) }
        return out
    }
}

/// A goal the agent keeps working toward until it holds (docs/integrations/agent-goal.md): Claude Code's /goal, whose hook checks the
/// condition each time it would stop, or a Codex thread goal.
nonisolated struct GoalInfo: Codable, Hashable, Sendable {
    var objective: String
    /// active / paused / blocked / usage_limited / budget_limited / complete (Claude Code's are only active or complete).
    var status: String
    /// Claude Code's latest check of the condition: why it holds, or what is still missing.
    var reason: String?
    var tokensUsed: Int?
    var tokenBudget: Int?
    var seconds: Int?
    var updatedAt: Date?

    var isComplete: Bool { status == "complete" }
    /// Still being worked on (anything else has stopped: done, paused, out of budget…).
    var isActive: Bool { status == "active" }

    /// The status in words, as the goal bar and its sheet say it.
    var statusLabel: String {
        switch status {
        case "active": String(localized: "Active")
        case "complete": String(localized: "Achieved")
        case "paused": String(localized: "Paused")
        case "blocked": String(localized: "Blocked")
        case "usage_limited": String(localized: "Usage Limit")
        case "budget_limited": String(localized: "Out of Budget")
        default: status
        }
    }

    /// The objective's first line, for the one-line bar.
    var headline: String {
        objective.split(whereSeparator: \.isNewline).first.map(String.init)?.trimmingCharacters(in: .whitespaces) ?? objective
    }

    enum CodingKeys: String, CodingKey {
        case objective, status, reason, seconds
        case tokensUsed = "tokens_used", tokenBudget = "token_budget", updatedAt = "updated_at"
    }
}

/// A /loop: Claude re-runs a prompt on its own, scheduling each next wakeup (kind "wakeup") or by cron ("cron").
nonisolated struct LoopInfo: Codable, Hashable, Sendable {
    var kind: String
    var prompt: String?
    var reason: String?
    var intervalSeconds: Int?
    var nextAt: Date?
    var cron: String?
    var ticks: Int?

    /// The task, without the "/loop" command word.
    var task: String {
        let p = (prompt ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        return p.hasPrefix("/loop") ? String(p.dropFirst(5)).trimmingCharacters(in: .whitespaces) : p
    }

    /// "Every 30 min" / "cron 33 17 * * *".
    var cadence: String? {
        if kind == "cron", let cron { return String(localized: "Cron \(cron)") }
        guard let s = intervalSeconds, s > 0 else { return nil }
        if s < 120 { return String(localized: "Every \(s) seconds") }
        if s < 7200 { return String(localized: "Every \(s / 60) minutes") }
        return String(localized: "Every \(s / 3600) hours")
    }

    enum CodingKeys: String, CodingKey {
        case kind, prompt, reason, cron, ticks
        case intervalSeconds = "interval_seconds", nextAt = "next_at"
    }
}

/// A Bash command or subagent running in the background (`run_in_background`), until it reports back.
nonisolated struct BackgroundTask: Codable, Identifiable, Hashable, Sendable {
    var id: String
    var kind: String // "shell" | "monitor" | "agent" | "workflow"
    var description: String?
    var command: String?
    var outputFile: String?
    var startedAt: Date?
    /// A Monitor stops by itself then; nil when it did not say.
    var expiresAt: Date? = nil
    /// A workflow's run: which of the session's `workflows` it is.
    var runID: String? = nil

    var isAgent: Bool { kind == "agent" }
    /// A multi-agent workflow (`kind: workflow`; its progress is in the session's `workflows`).
    var isWorkflow: Bool { kind == "workflow" }
    /// The hub reports one stall for the session's background commands. Delegated agents and workflows keep their clocks.
    func isStalled(since: Date?) -> Bool { since != nil && (kind == "shell" || kind == "monitor") }

    /// What to call it in one line: the description Claude gave, else the command.
    var title: String {
        if let d = description, !d.isEmpty { return d }
        return command?.components(separatedBy: "\n").first ?? (isWorkflow ? "Workflow" : isAgent ? String(localized: "Subagent [Models acd37b]") : String(localized: "Background command"))
    }

    enum CodingKeys: String, CodingKey {
        case id, kind, description, command
        case outputFile = "output_file", startedAt = "started_at", expiresAt = "expires_at", runID = "run_id"
    }
}

nonisolated extension Session {
    /// The same apart from what ticks on every step of a working agent: `rev` (the transcript grew) and `updatedAt`.
    /// Views that show neither take a push of only those as no change (docs/apple/ios-state.md「Step 2」).
    static func sameApartFromTicks(_ a: Session?, _ b: Session?) -> Bool {
        guard var a, var b else { return a == nil && b == nil }
        a.rev = nil
        b.rev = nil
        a.updatedAt = nil
        b.updatedAt = nil
        return a == b
    }

    /// The same as far as views about this one session show it (`AppModel.session(_:)`: its chat, its top bar, its
    /// menus): apart from the ticks and the last line and step, which only the lists and the task cards show
    /// (docs/apple/ios-state.md「Step 3」).
    static func sameForItsPage(_ a: Session?, _ b: Session?) -> Bool {
        sameApartFromTicks(a.map(\.withoutLine), b.map(\.withoutLine))
    }

    private var withoutLine: Session {
        var x = self
        x.lastText = nil
        x.activity = nil
        x.activityAt = nil
        // the step in the owner's words and its checklist: only the task rows show them (#25668)
        x.activitySummary = nil
        x.activityOriginal = nil
        x.checklist = nil
        // A running subagent's transcript time and last line tick with each of its steps: the page shows neither (its
        // sheet shows the time it started, its write time only when that is missing), and the whole chat page ran
        // again for each (#5602).
        x.subagents = x.subagents?.map { a in
            var a = a
            a.lastText = nil
            if a.startedAt != nil { a.updatedAt = nil }
            return a
        }
        return x
    }

    /// Row-only fields on a `summary=1` response are authoritative, while absent detail-only fields (embedded
    /// subagents, background tasks, workflows, queued messages, loop prompt, modes) stay intact from an earlier full
    /// row instead of being wiped when a summary list or child-list refresh lands.
    func preservingDetails(from old: Session?) -> Session {
        guard listWaiting != nil, let old, !old.unlisted else { return self }
        var row = self
        row.background = old.background
        row.subagents = old.subagents
        row.workflows = old.workflows
        if !row.assistant, row.undelivered == nil { row.undelivered = old.undelivered }
        row.queued = old.queued
        row.queuedUnconfirmed = old.queuedUnconfirmed
        row.queuedRelayed = old.queuedRelayed
        if row.withdrawnQueuedIDs == nil { row.withdrawnQueuedIDs = old.withdrawnQueuedIDs }
        // Not known here, or a hub that leaves them out of a summary; a chat that lost its last tag says `[]` (#38511).
        if row.tags == nil { row.tags = old.tags }
        if var loop = row.loop, (loop.prompt ?? "").isEmpty, let oldPrompt = old.loop?.prompt, !oldPrompt.isEmpty {
            loop.prompt = oldPrompt
            row.loop = loop
        }
        row.ports = old.ports
        if row.permissionMode == nil { row.permissionMode = old.permissionMode }
        row.bypassAvailable = old.bypassAvailable
        // The pending choice and the confirmed effort come from the same session snapshot.
        if row.pendingEffort == nil && old.pendingEffort == nil, row.effort == nil { row.effort = old.effort }
        row.efforts = old.efforts
        row.serviceTier = old.serviceTier
        row.serviceTiers = old.serviceTiers
        row.ultracode = old.ultracode
        row.launcher = old.launcher
        row.suggestion = old.suggestion
        row.suggestionRisky = old.suggestionRisky
        row.codexRoute = old.codexRoute
        row.codexRouteNote = old.codexRouteNote
        row.runtime = old.runtime
        row.runtimeFallback = old.runtimeFallback
        row.modelFallback = old.modelFallback
        row.modelRestore = old.modelRestore
        row.compaction = old.compaction
        row.asks = old.asks
        if row.pendingSwitch == nil { row.pendingSwitch = old.pendingSwitch }
        if row.pendingModel == nil { row.pendingModel = old.pendingModel }
        if row.engineHistory == nil { row.engineHistory = old.engineHistory }
        return row
    }

    /// True when the row is a complete snapshot rather than a `summary=1` list summary.
    nonisolated var isCompleteRow: Bool { !unlisted && listWaiting == nil }

    /// Projection of this row onto the wire contract consumed by `PersonaAgentSwitch`.
    nonisolated var agentSwitchFields: AgentSwitchSessionFields {
        AgentSwitchSessionFields(
            sessionId: SessionID(sessionID),
            machineId: machineID.isEmpty ? nil : MachineID(machineID),
            agent: agent.flatMap { $0.isEmpty ? nil : AgentSwitchEngine(rawValue: $0) },
            launcher: launcher,
            starting: starting,
            pendingSwitch: pendingSwitch,
            engineHistory: engineHistory,
            paneId: paneID,
            sourceKind: sourceKind,
            assistant: assistant,
            agentSurface: agentSurface,
            host: host
        )
    }
}

extension Session {
    /// Space this session belongs to, unique across machines (nil when it is not running in a host like herdr).
    var spaceKey: String? { spaceID.map { "\(machineID)/\($0)" } }

    /// Tab label, or "#n" when the label is just herdr's default number.
    nonisolated var slotLabel: String? {
        guard let name = slotName, !name.isEmpty else { return slotIndex.map { "#\($0)" } }
        if let i = slotIndex, name == String(i) { return "#\(i)" }
        return name
    }

    nonisolated var displayTitle: String { title.isEmpty || title == "Claude Code" ? folderName : title }
    /// The line a list row shows under the title: why it waits for you when its host says so, what it concluded or
    /// waits for once the hub triaged its turn (`workLine`), else the last words; Awaiting Reply's question first unless
    /// it is muted (`replyLine`).
    func listPreview(muted: Bool) -> String? {
        if awaitingFirstMessage == true, state != .needsYou { return String(localized: "Waiting for its first message") } // a Codex opened with no first message
        if state == .needsYou, let r = attentionReason, !r.isEmpty { return r } // a stale reason (offline, seen) stays out
        if state != .working, let r = failureReason, !r.isEmpty { return Session.failureText(r) }
        if let r = replyLine(muted: muted) { return r }
        if let c = closeoutPreview() { return c }
        if let w = workLine() { return w }
        return lastText.flatMap { $0.isEmpty ? nil : Fmt.plain($0) }
    }
    /// The closeout to show (the web's `shownCloseout`): one with a status this build knows, while the session is not
    /// working (a new turn has no closeout yet, and the previous turn's no longer says where the work stands).
    var shownCloseout: Closeout? {
        guard let w = work, let c = w.closeout, c.known != nil, state != .working, w.phase != "working" else { return nil }
        return c
    }
    /// A stopped session's line when its agent ended the turn with a closeout (the web's `closeoutPreview`): the hub's
    /// line as before (the closeout's own words when the hub gave none: the last words would be the raw block), then
    /// "merged · not deployed" where the agent said or the hub found it, a claim the hub found untrue marked. One
    /// string: the row truncates it like any other line.
    func closeoutPreview(now: Date = Date()) -> String? {
        guard let c = shownCloseout else { return nil }
        let line = workLine(now: now) ?? c.line ?? ""
        let suffix = c.suffix
        if line.isEmpty { return suffix.isEmpty ? nil : suffix }
        return suffix.isEmpty ? line : String(localized: "\(line) · \(suffix)")
    }
    /// The question an Awaiting Reply row shows: what the triage says it waits on the user for (blocked · user), else what
    /// its last reply asks; nil when it is not Awaiting Reply or names nothing.
    func replyLine(muted: Bool) -> String? {
        guard awaitsYourReply(muted: muted) else { return nil }
        if let w = work, w.phase == "blocked", w.on == "user", let line = w.line, !line.isEmpty { return line }
        return asks.flatMap { $0.isEmpty ? nil : Fmt.plain($0) }
    }
    /// The row's line for a stopped session the hub triaged (docs/assistant/agent-work.md, the web's `workLine`): 「✓ 结论」 when
    /// done, what it waits for when blocked, with when the hub acts next; nil while it works or before the triage.
    func workLine(now: Date = Date()) -> String? {
        guard let w = work, let line = w.line, !line.isEmpty, w.phase != "working", state != .working else { return nil }
        if w.phase == "done" { return "✓ " + line }
        guard let wake = w.wakeAt else { return line }
        let retry = w.on == "transient"
        let left = wake.timeIntervalSince(now)
        let when: String
        if left < 60 {
            when = retry ? String(localized: "retrying now") : String(localized: "waking now")
        } else {
            let after = Session.inMinutes(left)
            when = retry ? String(localized: "retrying in \(after)") : String(localized: "waking in \(after)")
        }
        return String(localized: "\(line) (\(when))")
    }
    /// 「12 分钟」「1 小时 5 分」「2 小时」: when the hub acts next, minutes are enough.
    static func inMinutes(_ seconds: TimeInterval) -> String {
        let m = Int((seconds / 60).rounded())
        if m < 60 { return String(localized: "\(m) min [Task Views 135d12]") }
        let h = m / 60
        return m % 60 == 0 ? String(localized: "\(h) hr") : String(localized: "\(h) hr \(m % 60) min")
    }
    /// A failure notice without the warning sign botmux starts it with: the app draws its own.
    static func failureText(_ reason: String) -> String {
        var t = Substring.UnicodeScalarView(reason.trimmingCharacters(in: .whitespaces).unicodeScalars)
        while let c = t.first, c == "\u{26A0}" || c == "\u{FE0F}" { t.removeFirst() }
        return String(t).trimmingCharacters(in: .whitespaces)
    }
    /// Open in Lark: the session's place outside Persona, a web link only.
    var externalLink: URL? {
        guard let s = externalURL, let u = URL(string: s), u.scheme?.lowercased() == "https" else { return nil }
        return u
    }

    /// Idle or unclassified: folded away in busy spaces (an Awaiting Reply one stays out: `AgentListOrder.stays`).
    nonisolated var isQuiet: Bool { agentView.isQuiet }
}

/// Unified agent state (docs/protocol/agent-states.md), computed by the hub from herdr status, pending interactions and
/// whether the result has been seen.
nonisolated enum AgentState: String, Codable, UnknownFallbackEnum, CaseIterable {
    case needsYou = "needs_you", working, unread, idle, offline, unknown

    static func unknownFallback(_ rawValue: String) -> Self { .unknown }

    /// Fallback for hubs older than the state field.
    init(status: SessionStatus) {
        switch status {
        case .blocked: self = .needsYou
        case .working: self = .working
        case .done: self = .unread
        case .idle: self = .idle
        case .offline: self = .offline
        case .unknown: self = .unknown
        }
    }

    /// Lower sorts first: what needs attention comes before what is quiet.
    var priority: Int {
        switch self {
        // Finished-unseen comes before working: it is waiting for you, a working agent is not (yet).
        case .needsYou: 0
        case .unread: 1
        case .working: 2
        case .idle: 3
        case .unknown: 4
        case .offline: 5
        }
    }

    var isLive: Bool { self != .offline }
}

/// The words of Delete Chat's confirmation (the web's `DeleteSessionDialog`).
nonisolated enum DeleteSessionText {
    /// `machine`: where its record stays (nil: unknown); `resume`: the command that continues it there (nil: none).
    static func message(title: String, machine: String?, resume: String?) -> String {
        switch (machine, resume) {
        case let (machine?, resume?):
            String(localized: "“\(title)” will be removed from the list on all your devices. Its chat history on \(machine) won't be deleted; continue it on the computer with \(resume) and it'll come back.")
        case let (machine?, nil):
            String(localized: "“\(title)” will be removed from the list on all your devices. Its chat history on \(machine) won't be deleted; it'll come back the next time it's used.")
        case let (nil, resume?):
            String(localized: "“\(title)” will be removed from the list on all your devices. Its chat history on the computer won't be deleted; continue it there with \(resume) and it'll come back.")
        case (nil, nil):
            String(localized: "“\(title)” will be removed from the list on all your devices. Its chat history on the computer won't be deleted; it'll come back the next time it's used.")
        }
    }
}

/// Where an agent was opened (`Session.source`, #2526): a Lark group, a terminal's tab, or a desktop app's own chat (an
/// Orca chat, #17056). Only the first two are filters of the Agents list.
nonisolated enum SessionSource: String, Sendable {
    case feishu, terminal, desktop
    var label: String {
        switch self {
        case .feishu: String(localized: "Lark Group [Models e86099]")
        case .terminal: String(localized: "In a Tab")
        case .desktop: String(localized: "Desktop App [Session Source]", comment: "Where an Agent was opened: a desktop app's own chat, such as Orca's")
        }
    }
}
