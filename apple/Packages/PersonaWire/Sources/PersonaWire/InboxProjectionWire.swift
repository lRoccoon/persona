import Foundation

// MARK: - Feature & Route Constants

/// Wire constants for RFC #23350 Stage 1/2/3 Inbox linked-task projection, follow targets, and task link governance.
public nonisolated enum InboxProjectionWire {
    public static let tasksInboxCapability = "tasks_inbox_v1"
    /// Hub `wsHello.features` entry advertised exclusively to `roleFull` credentials (`server/internal/hub/hello.go`).
    public static let devicePrefsFeature = "device_prefs_v1"
    public static let externalBindingsPath = "/api/v1/assistant/external-source-bindings"
}

// MARK: - Lenient Wire Enums

/// How a linked task is associated with an Inbox item (`server/internal/assistantwire/inbox_projection.go`).
public nonisolated enum InboxTaskVia: Codable, Hashable, Sendable {
    case link
    case entity
    case forward
    case agent
    case unknown(String)

    public init(rawValue: String) {
        let trimmed = rawValue.trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed {
        case "link": self = .link
        case "entity": self = .entity
        case "forward": self = .forward
        case "agent": self = .agent
        default: self = .unknown(trimmed)
        }
    }

    public var rawValue: String {
        switch self {
        case .link: "link"
        case .entity: "entity"
        case .forward: "forward"
        case .agent: "agent"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = (try? decoder.singleValueContainer().decode(String.self)) ?? ""
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Active lifecycle state projected on an Inbox-to-Task association.
/// N-1 compatibility: omitted or empty wire values normalize to `.confirmed`; unknown future values stay `.unknown`.
public nonisolated enum TaskLinkState: Codable, Hashable, Sendable {
    case suggested
    case confirmed
    case unknown(String)

    public init(rawValue: String?) {
        let trimmed = (rawValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed {
        case "", "confirmed": self = .confirmed
        case "suggested": self = .suggested
        default: self = .unknown(trimmed)
        }
    }

    public var rawValue: String {
        switch self {
        case .suggested: "suggested"
        case .confirmed: "confirmed"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try? decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// How an Inbox-to-Task association was created or discovered.
public nonisolated enum TaskLinkSourceKind: Codable, Hashable, Sendable {
    case manual
    case url
    case judge
    case forward
    case handoff
    case plan
    case binding
    case unknown(String)

    public init(rawValue: String) {
        let trimmed = rawValue.trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed {
        case "manual": self = .manual
        case "url": self = .url
        case "judge": self = .judge
        case "forward": self = .forward
        case "handoff": self = .handoff
        case "plan": self = .plan
        case "binding": self = .binding
        default: self = .unknown(trimmed)
        }
    }

    public var rawValue: String {
        switch self {
        case .manual: "manual"
        case .url: "url"
        case .judge: "judge"
        case .forward: "forward"
        case .handoff: "handoff"
        case .plan: "plan"
        case .binding: "binding"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = (try? decoder.singleValueContainer().decode(String.self)) ?? ""
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Optional classifier confidence tier for a projected task link.
public nonisolated enum TaskLinkConfidence: Codable, Hashable, Sendable {
    case high
    case medium
    case low
    case unknown(String)

    public init(rawValue: String) {
        let trimmed = rawValue.trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed {
        case "high": self = .high
        case "medium": self = .medium
        case "low": self = .low
        default: self = .unknown(trimmed)
        }
    }

    public var rawValue: String {
        switch self {
        case .high: "high"
        case .medium: "medium"
        case .low: "low"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = (try? decoder.singleValueContainer().decode(String.self)) ?? ""
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Latest rolling progress state projected from Task Workspace onto `InboxLinkedTask`.
public nonisolated enum TaskProgressState: Codable, Hashable, Sendable {
    case working
    case waitingOnYou
    case doneForReview
    case stuck
    case unknown(String)

    public init(rawValue: String) {
        let trimmed = rawValue.trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed {
        case "working": self = .working
        case "waiting_on_you": self = .waitingOnYou
        case "done_for_review": self = .doneForReview
        case "stuck": self = .stuck
        default: self = .unknown(trimmed)
        }
    }

    public var rawValue: String {
        switch self {
        case .working: "working"
        case .waitingOnYou: "waiting_on_you"
        case .doneForReview: "done_for_review"
        case .stuck: "stuck"
        case .unknown(let raw): raw
        }
    }

    /// Deterministic urgency rank aligned across Web, HarmonyOS, and Apple:
    /// `waiting_on_you > stuck > done_for_review > working > other`.
    public var urgencyRank: Int {
        switch self {
        case .waitingOnYou: 4
        case .stuck: 3
        case .doneForReview: 2
        case .working: 1
        case .unknown: 0
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = (try? decoder.singleValueContainer().decode(String.self)) ?? ""
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// What an `InboxFollow` wait subscribes to. Empty wire values normalize to `.unspecified` (legacy counterparty).
public nonisolated enum InboxFollowTargetKind: Codable, Hashable, Sendable {
    case counterparty
    case task
    case externalEntity
    case unspecified
    case unknown(String)

    public init(rawValue: String?) {
        let trimmed = (rawValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed {
        case "": self = .unspecified
        case "counterparty": self = .counterparty
        case "task": self = .task
        case "external_entity": self = .externalEntity
        default: self = .unknown(trimmed)
        }
    }

    public var rawValue: String {
        switch self {
        case .counterparty: "counterparty"
        case .task: "task"
        case .externalEntity: "external_entity"
        case .unspecified: ""
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try? decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Objective lifecycle state of a connector thread (`InboxConnector.thread_state` / server `ExternalEntityState`).
public nonisolated enum InboxConnectorThreadState: Codable, Hashable, Sendable {
    case open
    case merged
    case closed
    case resolved
    case approved
    case completed
    case draft
    case unknown(String)

    public init(rawValue: String) {
        let trimmed = rawValue.trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed.lowercased() {
        case "open": self = .open
        case "merged": self = .merged
        case "closed": self = .closed
        case "resolved": self = .resolved
        case "approved": self = .approved
        case "completed": self = .completed
        case "draft": self = .draft
        default: self = .unknown(trimmed)
        }
    }

    public static func parse(_ raw: String?) -> Self? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return Self(rawValue: trimmed)
    }

    public var rawValue: String {
        switch self {
        case .open: "open"
        case .merged: "merged"
        case .closed: "closed"
        case .resolved: "resolved"
        case .approved: "approved"
        case .completed: "completed"
        case .draft: "draft"
        case .unknown(let raw): raw
        }
    }

    public var isTerminal: Bool {
        switch self {
        case .merged, .closed, .resolved, .approved, .completed: true
        case .open, .draft, .unknown: false
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = (try? decoder.singleValueContainer().decode(String.self)) ?? ""
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Delivery route preview for a bindable external entity on an Inbox item.
public nonisolated enum InboxEntityDeliveryRoute: Codable, Hashable, Sendable {
    case agentIfLive
    case supervisorFirst
    case unknown(String)

    public init(rawValue: String) {
        let trimmed = rawValue.trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed {
        case "agent_if_live": self = .agentIfLive
        case "supervisor_first": self = .supervisorFirst
        default: self = .unknown(trimmed)
        }
    }

    public var rawValue: String {
        switch self {
        case .agentIfLive: "agent_if_live"
        case .supervisorFirst: "supervisor_first"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = (try? decoder.singleValueContainer().decode(String.self)) ?? ""
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

// MARK: - Projection DTOs

/// One linked task projected onto an Inbox item (`server/internal/assistantwire/inbox_projection.go`),
/// carrying all 18 Stage 1 + Stage 3 fields with N-1 omission tolerance.
public nonisolated struct InboxLinkedTask: Codable, Hashable, Identifiable, Sendable {
    public var id: String
    public var title: String
    public var phase: String
    public var via: InboxTaskVia
    public var bindingID: String?
    public var following: Bool
    public var linkID: String?
    public var linkState: TaskLinkState
    public var sourceKind: TaskLinkSourceKind?
    public var confidence: TaskLinkConfidence?
    public var progressState: TaskProgressState?
    public var progressSummary: String?
    public var progressOn: String?
    public var progressAt: String?
    public var leaderName: String?
    public var leaderMachineID: String?
    public var leaderSessionID: String?
    public var statusLine: String?

    enum CodingKeys: String, CodingKey {
        case id, title, phase, via, following, confidence
        case bindingID = "binding_id"
        case linkID = "link_id"
        case linkState = "link_state"
        case sourceKind = "source_kind"
        case progressState = "progress_state"
        case progressSummary = "progress_summary"
        case progressOn = "progress_on"
        case progressAt = "progress_at"
        case leaderName = "leader_name"
        case leaderMachineID = "leader_machine_id"
        case leaderSessionID = "leader_session_id"
        case statusLine = "status_line"
    }

    public init(
        id: String,
        title: String = "",
        phase: String = "",
        via: InboxTaskVia = .link,
        bindingID: String? = nil,
        following: Bool = false,
        linkID: String? = nil,
        linkState: TaskLinkState = .confirmed,
        sourceKind: TaskLinkSourceKind? = nil,
        confidence: TaskLinkConfidence? = nil,
        progressState: TaskProgressState? = nil,
        progressSummary: String? = nil,
        progressOn: String? = nil,
        progressAt: String? = nil,
        leaderName: String? = nil,
        leaderMachineID: String? = nil,
        leaderSessionID: String? = nil,
        statusLine: String? = nil
    ) {
        self.id = id
        self.title = title
        self.phase = phase
        self.via = via
        self.bindingID = bindingID
        self.following = following
        self.linkID = linkID
        self.linkState = linkState
        self.sourceKind = sourceKind
        self.confidence = confidence
        self.progressState = progressState
        self.progressSummary = progressSummary
        self.progressOn = progressOn
        self.progressAt = progressAt
        self.leaderName = leaderName
        self.leaderMachineID = leaderMachineID
        self.leaderSessionID = leaderSessionID
        self.statusLine = statusLine
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = ((try? c.decodeIfPresent(String.self, forKey: .id)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        title = ((try? c.decodeIfPresent(String.self, forKey: .title)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        phase = ((try? c.decodeIfPresent(String.self, forKey: .phase)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let rawVia = (try? c.decodeIfPresent(String.self, forKey: .via)) ?? ""
        via = InboxTaskVia(rawValue: rawVia)
        bindingID = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .bindingID))
        following = (try? c.decodeIfPresent(Bool.self, forKey: .following)) ?? false
        linkID = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .linkID))
        let rawLinkState = try? c.decodeIfPresent(String.self, forKey: .linkState)
        linkState = TaskLinkState(rawValue: rawLinkState)
        sourceKind = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .sourceKind)).map(TaskLinkSourceKind.init(rawValue:))
        confidence = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .confidence)).map(TaskLinkConfidence.init(rawValue:))
        progressState = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .progressState)).map(TaskProgressState.init(rawValue:))
        progressSummary = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .progressSummary))
        progressOn = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .progressOn))
        progressAt = Self.decodeProgressAt(in: c)
        leaderName = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .leaderName))
        // Keep raw characters intact on machine/session IDs so target validation can reject embedded control chars.
        leaderMachineID = Self.nonEmptyRaw(try? c.decodeIfPresent(String.self, forKey: .leaderMachineID))
        leaderSessionID = Self.nonEmptyRaw(try? c.decodeIfPresent(String.self, forKey: .leaderSessionID))
        statusLine = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .statusLine))
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(id, forKey: .id)
        try c.encode(title, forKey: .title)
        try c.encode(phase, forKey: .phase)
        try c.encode(via, forKey: .via)
        try c.encodeIfPresent(bindingID, forKey: .bindingID)
        if following { try c.encode(true, forKey: .following) }
        try c.encodeIfPresent(linkID, forKey: .linkID)
        try c.encode(linkState, forKey: .linkState)
        try c.encodeIfPresent(sourceKind, forKey: .sourceKind)
        try c.encodeIfPresent(confidence, forKey: .confidence)
        try c.encodeIfPresent(progressState, forKey: .progressState)
        try c.encodeIfPresent(progressSummary, forKey: .progressSummary)
        try c.encodeIfPresent(progressOn, forKey: .progressOn)
        try c.encodeIfPresent(progressAt, forKey: .progressAt)
        try c.encodeIfPresent(leaderName, forKey: .leaderName)
        try c.encodeIfPresent(leaderMachineID, forKey: .leaderMachineID)
        try c.encodeIfPresent(leaderSessionID, forKey: .leaderSessionID)
        try c.encodeIfPresent(statusLine, forKey: .statusLine)
    }

    private static func nonEmptyTrimmed(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }

    private static func nonEmptyRaw(_ value: String?) -> String? {
        guard let value, !value.isEmpty else { return nil }
        return value
    }

    private static func decodeProgressAt(in c: KeyedDecodingContainer<CodingKeys>) -> String? {
        guard let raw = Self.nonEmptyTrimmed(try? c.decodeIfPresent(String.self, forKey: .progressAt)) else { return nil }
        if let parsed = JSON.parseDate(raw), !parsed.isMeaningful {
            return nil
        }
        return raw
    }

    /// True when the link is an unconfirmed suggestion (`via != .entity && linkState == .suggested`).
    public var isSuggested: Bool {
        via != .entity && linkState == .suggested
    }

    /// True when the link is active and confirmed (`linkState == .confirmed`, including N-1 omitted `link_state`).
    public var isConfirmed: Bool {
        linkState == .confirmed
    }

    /// True when `phase` is a terminal task phase (`done` or `cancelled`).
    public var isTerminalPhase: Bool {
        let normalized = phase.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return normalized == "done" || normalized == "cancelled"
    }

    /// Trimmed non-empty `status_line`, or nil if absent/blank.
    public var trimmedStatusLine: String? {
        Self.nonEmptyTrimmed(statusLine)
    }

    /// Parsed meaningful `progress_at` instant, or nil when absent, unparseable, or Go zero-time.
    public var progressAtDate: Date? {
        guard let progressAt, let parsed = JSON.parseDate(progressAt), parsed.isMeaningful else { return nil }
        return parsed
    }

    /// Validated Leader session deep-link target, or nil when either coordinate is missing or unsafe.
    public var leaderSessionTarget: InboxLeaderSessionTarget? {
        InboxLeaderSessionTarget.resolve(
            machineID: leaderMachineID,
            sessionID: leaderSessionID,
            leaderName: leaderName
        )
    }
}

/// One linked personal to-do projected onto an Inbox item (`linked_personal_todos`).
public nonisolated struct InboxLinkedPersonalTodo: Codable, Hashable, Identifiable, Sendable {
    public var id: String
    public var title: String
    public var done: Bool

    public init(id: String, title: String = "", done: Bool = false) {
        self.id = id
        self.title = title
        self.done = done
    }

    enum CodingKeys: String, CodingKey { case id, title, done }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = ((try? c.decodeIfPresent(String.self, forKey: .id)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        title = ((try? c.decodeIfPresent(String.self, forKey: .title)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        done = (try? c.decodeIfPresent(Bool.self, forKey: .done)) ?? false
    }
}

/// One node in an `InboxExternalRef` path (`container` or `item`).
public nonisolated struct InboxExternalRefNode: Codable, Hashable, Sendable {
    public var kind: String
    public var id: String

    public init(kind: String = "", id: String = "") {
        self.kind = kind
        self.id = id
    }

    enum CodingKeys: String, CodingKey { case kind, id }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        kind = ((try? c.decodeIfPresent(String.self, forKey: .kind)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        id = ((try? c.decodeIfPresent(String.self, forKey: .id)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
    }
}

/// Identifies a node in an external source (`server/internal/assistantwire/external_sources.go`).
public nonisolated struct InboxExternalRef: Codable, Hashable, Sendable {
    public var provider: String
    public var channel: String?
    public var container: InboxExternalRefNode?
    public var item: InboxExternalRefNode?

    public init(provider: String = "", channel: String? = nil, container: InboxExternalRefNode? = nil, item: InboxExternalRefNode? = nil) {
        self.provider = provider
        self.channel = channel
        self.container = container
        self.item = item
    }

    enum CodingKeys: String, CodingKey { case provider, channel, container, item }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        provider = ((try? c.decodeIfPresent(String.self, forKey: .provider)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let ch = (try? c.decodeIfPresent(String.self, forKey: .channel))?.trimmingCharacters(in: .whitespacesAndNewlines)
        channel = ch?.isEmpty == false ? ch : nil
        container = try? c.decodeIfPresent(InboxExternalRefNode.self, forKey: .container)
        item = try? c.decodeIfPresent(InboxExternalRefNode.self, forKey: .item)
    }
}

/// One bindable external entity projected onto an Inbox item (`external_entities`).
public nonisolated struct InboxExternalEntity: Codable, Hashable, Sendable {
    public var ref: InboxExternalRef?
    public var kind: String
    public var label: String
    public var name: String?
    public var detail: String?
    public var defaultBind: Bool
    public var deliveryRoute: InboxEntityDeliveryRoute?

    enum CodingKeys: String, CodingKey {
        case ref, kind, label, name, detail
        case defaultBind = "default_bind"
        case deliveryRoute = "delivery_route"
    }

    public init(
        ref: InboxExternalRef? = nil,
        kind: String = "",
        label: String = "",
        name: String? = nil,
        detail: String? = nil,
        defaultBind: Bool = false,
        deliveryRoute: InboxEntityDeliveryRoute? = nil
    ) {
        self.ref = ref
        self.kind = kind
        self.label = label
        self.name = name
        self.detail = detail
        self.defaultBind = defaultBind
        self.deliveryRoute = deliveryRoute
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        ref = try? c.decodeIfPresent(InboxExternalRef.self, forKey: .ref)
        kind = ((try? c.decodeIfPresent(String.self, forKey: .kind)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        label = ((try? c.decodeIfPresent(String.self, forKey: .label)) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let rawName = (try? c.decodeIfPresent(String.self, forKey: .name))?.trimmingCharacters(in: .whitespacesAndNewlines)
        name = rawName?.isEmpty == false ? rawName : nil
        let rawDetail = (try? c.decodeIfPresent(String.self, forKey: .detail))?.trimmingCharacters(in: .whitespacesAndNewlines)
        detail = rawDetail?.isEmpty == false ? rawDetail : nil
        defaultBind = (try? c.decodeIfPresent(Bool.self, forKey: .defaultBind)) ?? false
        if let rawRoute = (try? c.decodeIfPresent(String.self, forKey: .deliveryRoute))?.trimmingCharacters(in: .whitespacesAndNewlines),
           !rawRoute.isEmpty {
            deliveryRoute = InboxEntityDeliveryRoute(rawValue: rawRoute)
        } else {
            deliveryRoute = nil
        }
    }
}

/// Follow-up wait specification on an Inbox item (`spec/fixtures/inbox/now.json` + Stage 2 structured targets).
/// Backward-compatible with N-1 hubs that only send `who`, `next`, `check_at`.
public nonisolated struct InboxFollow: Codable, Hashable, Sendable {
    public var who: String?
    public var next: String?
    public var checkAt: Date?
    public var targetKind: InboxFollowTargetKind?
    public var taskID: String?
    public var externalRef: String?
    public var note: String?
    public var checks: Int?
    public var due: Bool?

    enum CodingKeys: String, CodingKey {
        case who, next, note, checks, due
        case checkAt = "check_at"
        case targetKind = "target_kind"
        case taskID = "task_id"
        case externalRef = "external_ref"
    }

    public init(
        who: String? = nil,
        next: String? = nil,
        checkAt: Date? = nil,
        targetKind: InboxFollowTargetKind? = nil,
        taskID: String? = nil,
        externalRef: String? = nil,
        note: String? = nil,
        checks: Int? = nil,
        due: Bool? = nil
    ) {
        self.who = who
        self.next = next
        self.checkAt = checkAt
        self.targetKind = targetKind
        self.taskID = taskID
        self.externalRef = externalRef
        self.note = note
        self.checks = checks
        self.due = due
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        who = try? c.decodeIfPresent(String.self, forKey: .who)
        next = try? c.decodeIfPresent(String.self, forKey: .next)
        checkAt = Self.decodeFlexibleDate(in: c, forKey: .checkAt)
        if let rawKind = try? c.decodeIfPresent(String.self, forKey: .targetKind) {
            let trimmed = rawKind.trimmingCharacters(in: .whitespacesAndNewlines)
            targetKind = trimmed.isEmpty ? .unspecified : InboxFollowTargetKind(rawValue: trimmed)
        } else {
            targetKind = nil
        }
        let rawTaskID = (try? c.decodeIfPresent(String.self, forKey: .taskID))?.trimmingCharacters(in: .whitespacesAndNewlines)
        taskID = rawTaskID?.isEmpty == false ? rawTaskID : nil
        let rawExternalRef = (try? c.decodeIfPresent(String.self, forKey: .externalRef))?.trimmingCharacters(in: .whitespacesAndNewlines)
        externalRef = rawExternalRef?.isEmpty == false ? rawExternalRef : nil
        let rawNote = (try? c.decodeIfPresent(String.self, forKey: .note))?.trimmingCharacters(in: .whitespacesAndNewlines)
        note = rawNote?.isEmpty == false ? rawNote : nil
        checks = try? c.decodeIfPresent(Int.self, forKey: .checks)
        due = try? c.decodeIfPresent(Bool.self, forKey: .due)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encodeIfPresent(who, forKey: .who)
        try c.encodeIfPresent(next, forKey: .next)
        try c.encodeIfPresent(checkAt, forKey: .checkAt)
        if let targetKind, targetKind != .unspecified {
            try c.encode(targetKind, forKey: .targetKind)
        }
        try c.encodeIfPresent(taskID, forKey: .taskID)
        try c.encodeIfPresent(externalRef, forKey: .externalRef)
        try c.encodeIfPresent(note, forKey: .note)
        try c.encodeIfPresent(checks, forKey: .checks)
        try c.encodeIfPresent(due, forKey: .due)
    }

    private static func decodeFlexibleDate(in c: KeyedDecodingContainer<CodingKeys>, forKey key: CodingKeys) -> Date? {
        if let raw = try? c.decodeIfPresent(String.self, forKey: key) {
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty, let date = JSON.parseDate(trimmed), date.isMeaningful else { return nil }
            return date
        }
        if let date = try? c.decodeIfPresent(Date.self, forKey: key), date.isMeaningful {
            return date
        }
        return nil
    }
}

// MARK: - Leader Session Deep-Link Target

/// Validated session coordinates for opening a linked task's Leader conversation.
public nonisolated struct InboxLeaderSessionTarget: Hashable, Sendable {
    public let machineID: String
    public let sessionID: String
    public let leaderName: String?

    public init(machineID: String, sessionID: String, leaderName: String? = nil) {
        self.machineID = machineID
        self.sessionID = sessionID
        self.leaderName = leaderName
    }

    /// Validates both `machineID` and `sessionID`: both must be non-empty, neither `.` nor `..`,
    /// and free of ASCII/Unicode control characters (including line/paragraph separators U+2028/U+2029).
    public static func resolve(machineID: String?, sessionID: String?, leaderName: String? = nil) -> Self? {
        guard let mid = validateSegment(machineID), let sid = validateSegment(sessionID) else { return nil }
        let name = leaderName?.trimmingCharacters(in: .whitespacesAndNewlines)
        return Self(machineID: mid, sessionID: sid, leaderName: name?.isEmpty == false ? name : nil)
    }

    private static func validateSegment(_ raw: String?) -> String? {
        guard let raw, !raw.isEmpty else { return nil }
        for scalar in raw.unicodeScalars {
            if CharacterSet.controlCharacters.contains(scalar) || scalar.value == 0x2028 || scalar.value == 0x2029 {
                return nil
            }
        }
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed != ".", trimmed != ".." else { return nil }
        return trimmed
    }
}

// MARK: - Structured Follow Target

/// Resolved structured waiting target (`task` or `external_entity`) from an active `InboxFollow`.
public nonisolated struct InboxFollowTarget: Hashable, Sendable {
    public enum Kind: Hashable, Sendable {
        case task(taskID: String)
        case externalEntity(ref: String)
    }

    public let kind: Kind
    public let label: String
    public let checkAt: Date?
    public let next: String?
    public let note: String?

    public init(kind: Kind, label: String, checkAt: Date? = nil, next: String? = nil, note: String? = nil) {
        self.kind = kind
        self.label = label
        self.checkAt = checkAt
        self.next = next
        self.note = note
    }
}

// MARK: - Governance Gate

/// Manager capability summary read from `GET /api/v1/managers` for task-inbox governance checks.
public nonisolated struct InboxManagerCapabilityEntry: Hashable, Sendable {
    public let id: String
    public let online: Bool
    public let tasksInbox: Bool

    public init(id: String, online: Bool, tasksInbox: Bool) {
        self.id = id
        self.online = online
        self.tasksInbox = tasksInbox
    }
}

/// Capability and authorization inputs for Inbox task-link governance.
public nonisolated struct InboxTaskGovernanceContext: Hashable, Sendable {
    public let helloFeatures: Set<String>
    public let roster: [InboxManagerCapabilityEntry]
    public let defaultManager: String?
    public let targetManager: String?
    public let viewerRole: String?

    public init(
        helloFeatures: Set<String> = [],
        roster: [InboxManagerCapabilityEntry] = [],
        defaultManager: String? = nil,
        targetManager: String? = nil,
        viewerRole: String? = nil
    ) {
        self.helloFeatures = helloFeatures
        self.roster = roster
        self.defaultManager = defaultManager
        self.targetManager = targetManager
        self.viewerRole = viewerRole
    }
}

/// Per-link governance actions permitted on a single `InboxLinkedTask`.
public nonisolated struct InboxTaskLinkActions: Hashable, Sendable {
    public let canConfirm: Bool
    public let canDismiss: Bool
    public let canUnlink: Bool
    public let canRebind: Bool
    public let canStopFollowing: Bool

    public var hasAnyAction: Bool {
        canConfirm || canDismiss || canUnlink || canRebind || canStopFollowing
    }

    public static let none = Self(
        canConfirm: false,
        canDismiss: false,
        canUnlink: false,
        canRebind: false,
        canStopFollowing: false
    )

    public init(
        canConfirm: Bool,
        canDismiss: Bool,
        canUnlink: Bool,
        canRebind: Bool,
        canStopFollowing: Bool
    ) {
        self.canConfirm = canConfirm
        self.canDismiss = canDismiss
        self.canUnlink = canUnlink
        self.canRebind = canRebind
        self.canStopFollowing = canStopFollowing
    }
}

// MARK: - TaskInboxRoutes Request Builder

/// Request body for `POST /api/v1/tasks/{id}/inbox-items/{inbox_id}/rebind`.
public nonisolated struct TaskInboxRebindBody: Codable, Hashable, Sendable {
    public let toTaskID: String

    enum CodingKeys: String, CodingKey {
        case toTaskID = "to_task_id"
    }

    public init(toTaskID: String) {
        self.toTaskID = toTaskID.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}

/// Encoded HTTP request spec produced by `TaskInboxRoutes`, aligned with `server/internal/assistant/task/taskapp/routes.go`.
public nonisolated struct TaskInboxRequest: Hashable, Sendable {
    public enum Method: String, Hashable, Sendable {
        case post = "POST"
        case delete = "DELETE"
    }

    public let method: Method
    public let percentEncodedPath: String
    public let rebindBody: TaskInboxRebindBody?

    public init(method: Method, percentEncodedPath: String, rebindBody: TaskInboxRebindBody? = nil) {
        self.method = method
        self.percentEncodedPath = percentEncodedPath
        self.rebindBody = rebindBody
    }
}

/// Route and request builders for Inbox-to-Task link governance and external binding deletion.
/// Every path segment is strictly percent-encoded via `HubPath.segment`.
public nonisolated enum TaskInboxRoutes {
    /// `POST /api/v1/tasks/{id}/inbox-items/{inbox_id}/confirm`
    public static func confirm(taskID: String, inboxID: String) -> TaskInboxRequest {
        let t = HubPath.segment(taskID.trimmingCharacters(in: .whitespacesAndNewlines))
        let i = HubPath.segment(inboxID.trimmingCharacters(in: .whitespacesAndNewlines))
        return TaskInboxRequest(method: .post, percentEncodedPath: "/api/v1/tasks/\(t)/inbox-items/\(i)/confirm")
    }

    /// `DELETE /api/v1/tasks/{id}/inbox-items/{inbox_id}` (unlinks confirmed link or dismisses suggested link).
    public static func unlink(taskID: String, inboxID: String) -> TaskInboxRequest {
        let t = HubPath.segment(taskID.trimmingCharacters(in: .whitespacesAndNewlines))
        let i = HubPath.segment(inboxID.trimmingCharacters(in: .whitespacesAndNewlines))
        return TaskInboxRequest(method: .delete, percentEncodedPath: "/api/v1/tasks/\(t)/inbox-items/\(i)")
    }

    /// `POST /api/v1/tasks/{id}/inbox-items/{inbox_id}/rebind` with `{"to_task_id": ...}`.
    public static func rebind(taskID: String, inboxID: String, toTaskID: String) -> TaskInboxRequest {
        let t = HubPath.segment(taskID.trimmingCharacters(in: .whitespacesAndNewlines))
        let i = HubPath.segment(inboxID.trimmingCharacters(in: .whitespacesAndNewlines))
        return TaskInboxRequest(
            method: .post,
            percentEncodedPath: "/api/v1/tasks/\(t)/inbox-items/\(i)/rebind",
            rebindBody: TaskInboxRebindBody(toTaskID: toTaskID)
        )
    }

    /// `DELETE /api/v1/assistant/external-source-bindings/{id}`
    public static func deleteExternalBinding(id: String) -> TaskInboxRequest {
        let b = HubPath.segment(id.trimmingCharacters(in: .whitespacesAndNewlines))
        return TaskInboxRequest(method: .delete, percentEncodedPath: "\(InboxProjectionWire.externalBindingsPath)/\(b)")
    }

    /// Checks whether a caller-supplied path identifier is non-empty and free of control characters.
    public static func isValidSegment(_ raw: String) -> Bool {
        for scalar in raw.unicodeScalars {
            if CharacterSet.controlCharacters.contains(scalar) || scalar.value == 0x2028 || scalar.value == 0x2029 {
                return false
            }
        }
        return !raw.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }
}

// MARK: - Pure Projection & Governance Logic

/// Pure deterministic Inbox projection, waiting/done classification, and governance rules shared across all Apple targets.
public nonisolated enum InboxProjectionLogic {
    /// Drops entries with blank `id` and deduplicates by `id`, preserving first-seen input order.
    public static func sanitizedLinkedTasks(_ tasks: [InboxLinkedTask]) -> [InboxLinkedTask] {
        var seen: Set<String> = []
        var out: [InboxLinkedTask] = []
        out.reserveCapacity(tasks.count)
        for task in tasks {
            let id = task.id.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !id.isEmpty, seen.insert(id).inserted else { continue }
            out.append(task)
        }
        return out
    }

    /// Splits linked tasks into Confirmed and Suggested groups, excluding unknown future `link_state` values.
    public static func partitionLinkedTasks(
        _ tasks: [InboxLinkedTask]
    ) -> (confirmed: [InboxLinkedTask], suggested: [InboxLinkedTask]) {
        let clean = sanitizedLinkedTasks(tasks)
        var confirmed: [InboxLinkedTask] = []
        var suggested: [InboxLinkedTask] = []
        for task in clean {
            if task.isConfirmed {
                confirmed.append(task)
            } else if task.isSuggested {
                suggested.append(task)
            }
        }
        return (confirmed, suggested)
    }

    /// Deterministic primary confirmed linked task selection aligned isomorphically with HarmonyOS `#24986`:
    /// Strictly excludes `suggested`, `unknown` link states, and blank `id`.
    /// 1. Non-empty `status_line` outranks empty `status_line` (when all confirmed tasks lack `status_line`, still returns the highest-priority confirmed task).
    /// 2. Non-terminal phase (`phase != "done" && phase != "cancelled"`) outranks terminal phase.
    /// 3. `progress_state` urgency: `waiting_on_you > stuck > done_for_review > working > other`.
    /// 4. `following == true` outranks `following == false`.
    /// 5. Newer `progress_at` outranks older / absent `progress_at`.
    /// 6. Original input order breaks remaining ties stably.
    public static func primaryConfirmedLinkedTask(_ tasks: [InboxLinkedTask]) -> InboxLinkedTask? {
        let clean = sanitizedLinkedTasks(tasks)
        var best: (task: InboxLinkedTask, index: Int)?
        for (index, task) in clean.enumerated() {
            guard task.isConfirmed else { continue }
            if let current = best {
                if ranksHigher(task, at: index, than: current.task, at: current.index) {
                    best = (task, index)
                }
            } else {
                best = (task, index)
            }
        }
        return best?.task
    }

    private static func ranksHigher(
        _ lhs: InboxLinkedTask,
        at lhsIndex: Int,
        than rhs: InboxLinkedTask,
        at rhsIndex: Int
    ) -> Bool {
        // Level 1: non-empty status_line outranks empty status_line.
        let lhsHasStatus = lhs.trimmedStatusLine != nil
        let rhsHasStatus = rhs.trimmedStatusLine != nil
        if lhsHasStatus != rhsHasStatus { return lhsHasStatus }

        // Level 2: non-terminal phase outranks terminal phase.
        let lhsActive = !lhs.isTerminalPhase
        let rhsActive = !rhs.isTerminalPhase
        if lhsActive != rhsActive { return lhsActive }

        // Level 3: progress_state urgency.
        let lhsUrgency = lhs.progressState?.urgencyRank ?? 0
        let rhsUrgency = rhs.progressState?.urgencyRank ?? 0
        if lhsUrgency != rhsUrgency { return lhsUrgency > rhsUrgency }

        // Level 4: following == true first.
        if lhs.following != rhs.following { return lhs.following }

        // Level 5: newer progress_at first (nanosecond-precise when RFC3339 strings are present).
        switch compareProgressAt(lhs.progressAt, rhs.progressAt) {
        case .orderedDescending: return true
        case .orderedAscending: return false
        case .orderedSame: break
        }

        // Level 6: stable original input order.
        return lhsIndex < rhsIndex
    }

    private static func compareProgressAt(_ lhs: String?, _ rhs: String?) -> ComparisonResult {
        let lValid = lhs.flatMap { raw -> String? in
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard let date = JSON.parseDate(trimmed), date.isMeaningful else { return nil }
            return trimmed
        }
        let rValid = rhs.flatMap { raw -> String? in
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard let date = JSON.parseDate(trimmed), date.isMeaningful else { return nil }
            return trimmed
        }
        switch (lValid, rValid) {
        case (nil, nil): return .orderedSame
        case (_?, nil): return .orderedDescending
        case (nil, _?): return .orderedAscending
        case (let l?, let r?):
            return JSON.compareOccurrenceTimes(l, r) ?? .orderedSame
        }
    }

    /// Selects the list-row linked-task `status_line` for an open item, suppressing it when done,
    /// when only suggested/unknown tasks exist, or when it would duplicate an already-rendered `now` / `follow` line.
    public static func rowLinkedTaskStatusLine(
        linkedTasks: [InboxLinkedTask],
        isDone: Bool,
        renderedNow: String? = nil,
        renderedFollow: String? = nil
    ) -> (task: InboxLinkedTask, statusLine: String)? {
        guard !isDone,
              let primary = primaryConfirmedLinkedTask(linkedTasks),
              let statusLine = primary.trimmedStatusLine
        else { return nil }
        if duplicates(statusLine, existing: renderedNow) || duplicates(statusLine, existing: renderedFollow) {
            return nil
        }
        return (primary, statusLine)
    }

    private static func duplicates(_ candidate: String, existing: String?) -> Bool {
        guard let existing = existing?.trimmingCharacters(in: .whitespacesAndNewlines), !existing.isEmpty else {
            return false
        }
        return existing == candidate || existing.contains(candidate)
    }

    // MARK: Done & Waiting Parity (Web InboxEvent.tsx:352-364)

    /// Done predicate compatible with both `done_at != nil` and terminal `now` keys (`done_*`).
    public static func isDone(doneAt: Date?, now: String?) -> Bool {
        if doneAt != nil { return true }
        return now?.hasPrefix("done_") == true
    }

    /// Suppresses stale `"waiting"` when an item is already done (e.g. optimistic local filing).
    public static func effectiveNowKey(doneAt: Date?, now: String?) -> String? {
        if isDone(doneAt: doneAt, now: now) && now == "waiting" {
            return nil
        }
        return now
    }

    /// Waiting predicate strictly aligned with `web/src/views/inbox/InboxEvent.tsx:363`:
    /// `!done && (effectiveNow !== undefined ? item.now === "waiting" : !item.suggestion && handling?.state === "waiting")`.
    /// Guarantees stale `follow` metadata never renders on non-waiting or done items.
    public static func isWaiting(
        doneAt: Date?,
        now: String?,
        hasEffectiveNow: Bool,
        hasSuggestion: Bool,
        handlingState: String?
    ) -> Bool {
        guard !isDone(doneAt: doneAt, now: now) else { return false }
        if hasEffectiveNow {
            return now == "waiting"
        }
        return !hasSuggestion && handlingState == "waiting"
    }

    /// Resolves structured `task` / `external_entity` follow target only while `isWaiting == true`.
    public static func resolveFollowTarget(
        follow: InboxFollow?,
        linkedTasks: [InboxLinkedTask],
        isWaiting: Bool
    ) -> InboxFollowTarget? {
        guard isWaiting, let follow else { return nil }
        let next = nonEmptyTrimmed(follow.next)
        let note = nonEmptyTrimmed(follow.note)
        switch follow.targetKind {
        case .task?:
            guard let taskID = nonEmptyTrimmed(follow.taskID) else { return nil }
            let linkedTitle = linkedTasks.first(where: { $0.id == taskID }).flatMap { nonEmptyTrimmed($0.title) }
            let label = linkedTitle ?? nonEmptyTrimmed(follow.who) ?? taskID
            return InboxFollowTarget(kind: .task(taskID: taskID), label: label, checkAt: follow.checkAt, next: next, note: note)
        case .externalEntity?:
            guard let ref = nonEmptyTrimmed(follow.externalRef) else { return nil }
            let label = nonEmptyTrimmed(follow.who) ?? ref
            return InboxFollowTarget(kind: .externalEntity(ref: ref), label: label, checkAt: follow.checkAt, next: next, note: note)
        case .counterparty?, .unspecified?, .unknown?, nil:
            return nil
        }
    }

    // MARK: Governance Capability & Role Gate

    /// Checks whether the target manager (or single-manager Hub) explicitly advertises `tasks_inbox_v1`.
    public static func supportsTasksInbox(_ ctx: InboxTaskGovernanceContext) -> Bool {
        let explicitTarget = nonEmptyTrimmed(ctx.targetManager)
        let effectiveTarget = explicitTarget ?? nonEmptyTrimmed(ctx.defaultManager)
        if !ctx.roster.isEmpty, let target = effectiveTarget {
            if let entry = ctx.roster.first(where: { $0.id == target }) {
                return entry.online && entry.tasksInbox
            }
            // Explicit non-default manager absent from the live roster fails closed.
            if explicitTarget != nil {
                return false
            }
        }
        return ctx.helloFeatures.contains(InboxProjectionWire.tasksInboxCapability)
    }

    /// Fail-closed viewer role derivation from a live Hub connection's authenticated `hello`.
    /// - Demo links return `"full"`.
    /// - Real Hubs require BOTH an active `.connected` socket AND `surfaceCapabilitiesConfig == link.config`.
    /// - `wsHello.read_only == true` returns `"read_only"`.
    /// - Only `roleFull` credentials receive `"device_prefs_v1"` in `wsHello.features` (`server/internal/hub/hello.go`);
    ///   `roleAnswer` and `roleScoped` omit it and therefore fail closed as `nil`.
    public static func resolveViewerRole(
        isDemo: Bool,
        isConnected: Bool,
        capabilitiesMatchConfig: Bool,
        readOnly: Bool,
        helloFeatures: Set<String>
    ) -> String? {
        if isDemo { return "full" }
        guard isConnected, capabilitiesMatchConfig else { return nil }
        if readOnly { return "read_only" }
        return helloFeatures.contains(InboxProjectionWire.devicePrefsFeature) ? "full" : nil
    }

    /// Strict fail-closed viewer role check: only `"full"` may perform task-link governance writes.
    /// Empty, nil, `"read_only"`, `"answer"`, `"answer_only"`, and `"scoped"` all return `false`.
    public static func isFullViewerRole(_ viewerRole: String?) -> Bool {
        guard let role = nonEmptyTrimmed(viewerRole) else { return false }
        return role.lowercased() == "full"
    }

    /// Governance writes require BOTH `tasks_inbox_v1` capability AND `viewerRole == "full"`.
    public static func canGovern(_ ctx: InboxTaskGovernanceContext) -> Bool {
        isFullViewerRole(ctx.viewerRole) && supportsTasksInbox(ctx)
    }

    /// Resolves permitted per-link governance actions.
    /// When `via == .entity` and `binding_id` is absent/empty, neither `unlink` nor `stopFollowing` is allowed.
    public static func resolveActions(for task: InboxLinkedTask, canGovern: Bool) -> InboxTaskLinkActions {
        guard canGovern, nonEmptyTrimmed(task.id) != nil else { return .none }
        let isEntity = task.via == .entity
        let suggested = task.isSuggested
        let confirmed = task.isConfirmed
        let hasBindingID = nonEmptyTrimmed(task.bindingID) != nil
        return InboxTaskLinkActions(
            canConfirm: suggested,
            canDismiss: !isEntity && suggested,
            canUnlink: !isEntity && confirmed,
            canRebind: !isEntity && (confirmed || suggested),
            canStopFollowing: isEntity && confirmed && hasBindingID
        )
    }

    private static func nonEmptyTrimmed(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }
}
