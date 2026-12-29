import Foundation
import PersonaWire
import TasksKernel

// MARK: - Direction OKR Query

/// Read-only query for `GET /api/v1/modules/task-workspace/okr/directions/{id}` (#41219).
/// By default `includePresentation` is `false` so no custom presentation or fact rows are requested.
/// When the user explicitly expands custom details, `includePresentation: true` sends `presentation=view`
/// along with 1-indexed `page` and optional pinned `observation_id` to prevent cross-batch mixing.
public struct DirectionOKRBoardQuery: Equatable, Sendable {
    public let tenureID: String?
    public let includePresentation: Bool
    public let page: Int?
    public let observationID: String?

    public init(
        tenureID: String? = nil,
        includePresentation: Bool = false,
        page: Int? = nil,
        observationID: String? = nil
    ) {
        self.tenureID = NonEmptyString.normalize(tenureID)
        self.includePresentation = includePresentation
        if includePresentation, let page, page >= 1 {
            self.page = page
        } else {
            self.page = nil
        }
        if includePresentation, let trimmedObs = NonEmptyString.normalize(observationID) {
            self.observationID = trimmedObs
        } else {
            self.observationID = nil
        }
    }

    var queryItems: [URLQueryItem] {
        var items: [URLQueryItem] = []
        if let tenureID {
            items.append(URLQueryItem(name: "tenure_id", value: tenureID))
        }
        if includePresentation {
            items.append(URLQueryItem(name: "presentation", value: "view"))
            if let page {
                items.append(URLQueryItem(name: "page", value: String(page)))
            }
            if let observationID {
                items.append(URLQueryItem(name: "observation_id", value: observationID))
            }
        }
        return items
    }
}

// MARK: - Unavailable Error Classification

/// Returns `true` when the Direction OKR endpoint is disabled, missing on an older Hub,
/// or record storage / direction is unavailable (404 / 501 / 503).
public func isDirectionOKRUnavailable(_ error: any Error) -> Bool {
    guard let requestError = error as? TaskRequestError else { return false }
    guard case .http(let status, let code, _) = requestError else { return false }
    if status == 404 || status == 501 || status == 503 {
        return true
    }
    return code == "storage_unavailable" || code == "direction_not_found"
}

// MARK: - Wire Enums (Forward-Compatible)

public enum DirectionOKRCyclePhase: UnknownFallbackEnum {
    case planning
    case tracking
    case review
    case closed
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "planning": self = .planning
        case "tracking": self = .tracking
        case "review": self = .review
        case "closed": self = .closed
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRCycleStatus: UnknownFallbackEnum {
    case draft
    case active
    case paused
    case completed
    case archived
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "draft": self = .draft
        case "active": self = .active
        case "paused": self = .paused
        case "completed": self = .completed
        case "archived": self = .archived
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRMetricDirection: UnknownFallbackEnum {
    case lowerIsBetter
    case higherIsBetter
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "lower_is_better": self = .lowerIsBetter
        case "higher_is_better": self = .higherIsBetter
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRSeriesRole: UnknownFallbackEnum {
    case primary
    case control
    case history
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "primary": self = .primary
        case "control": self = .control
        case "history": self = .history
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRMeasurementTrust: UnknownFallbackEnum {
    case missing
    case trusted
    case provisional
    case untrusted
    case definitionChanged
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "missing": self = .missing
        case "trusted": self = .trusted
        case "provisional": self = .provisional
        case "untrusted": self = .untrusted
        case "definition_changed": self = .definitionChanged
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRTargetStatus: UnknownFallbackEnum {
    case notConfigured
    case noBaseline
    case noMeasurement
    case achieved
    case notAchieved
    case incomparable
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "not_configured": self = .notConfigured
        case "no_baseline": self = .noBaseline
        case "no_measurement": self = .noMeasurement
        case "achieved": self = .achieved
        case "not_achieved": self = .notAchieved
        case "incomparable": self = .incomparable
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRBudgetStatus: UnknownFallbackEnum {
    case notConfigured
    case unknown
    case within
    case exceeded
    case other(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "not_configured": self = .notConfigured
        case "unknown": self = .unknown
        case "within": self = .within
        case "exceeded": self = .exceeded
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .other(rawValue) }
}

public enum DirectionOKRBudgetAnomaly: UnknownFallbackEnum {
    case notConfigured
    case unknown
    case none
    case pendingRetest
    case persistentExceeded
    case other(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "not_configured": self = .notConfigured
        case "unknown": self = .unknown
        case "none": self = .none
        case "pending_retest": self = .pendingRetest
        case "persistent_exceeded": self = .persistentExceeded
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .other(rawValue) }
}

public enum DirectionOKRChangeSignificance: UnknownFallbackEnum {
    case observing
    case normalJitter
    case pendingRetest
    case confirmedChange
    case noChange
    case incomparable
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "observing": self = .observing
        case "normal_jitter": self = .normalJitter
        case "pending_retest": self = .pendingRetest
        case "confirmed_change": self = .confirmedChange
        case "no_change": self = .noChange
        case "incomparable": self = .incomparable
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRAttributionStatus: UnknownFallbackEnum {
    case none
    case verifiedSelf
    case verifiedExternal
    case mixed
    case unverified
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "none": self = .none
        case "verified_self": self = .verifiedSelf
        case "verified_external": self = .verifiedExternal
        case "mixed": self = .mixed
        case "unverified": self = .unverified
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRFreshnessState: UnknownFallbackEnum {
    case fresh
    case stale
    case missing
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "fresh": self = .fresh
        case "stale": self = .stale
        case "missing": self = .missing
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRCollectionState: UnknownFallbackEnum {
    case active
    case unauthorized
    case offline
    case unconfigured
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "active": self = .active
        case "unauthorized": self = .unauthorized
        case "offline": self = .offline
        case "unconfigured": self = .unconfigured
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRBindingState: UnknownFallbackEnum {
    case off
    case unbound
    case unavailable
    case bound
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "off": self = .off
        case "unbound": self = .unbound
        case "unavailable": self = .unavailable
        case "bound": self = .bound
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRPresentationKind: UnknownFallbackEnum {
    case table
    case matrixGrid
    case chart
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "table": self = .table
        case "matrix_grid": self = .matrixGrid
        case "chart": self = .chart
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

public enum DirectionOKRPresentationStatus: UnknownFallbackEnum {
    case active
    case unconfigured
    case contractChanged
    case coherenceConflict
    case noFacts
    case viewTooLarge
    case unknown(String)

    public init?(knownWireValue: String) {
        switch knownWireValue {
        case "active": self = .active
        case "unconfigured": self = .unconfigured
        case "contract_changed": self = .contractChanged
        case "coherence_conflict": self = .coherenceConflict
        case "no_facts": self = .noFacts
        case "view_too_large": self = .viewTooLarge
        default: return nil
        }
    }

    public static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }
}

// MARK: - Wire Structs

public struct DirectionOKRControls: Decodable, Equatable, Sendable {
    public let uiVisible: Bool
    public let targetAccepted: Bool
    public let collectionAuthorized: Bool
    public let alertsSubscribed: Bool

    public init(
        uiVisible: Bool = true,
        targetAccepted: Bool = false,
        collectionAuthorized: Bool = false,
        alertsSubscribed: Bool = false
    ) {
        self.uiVisible = uiVisible
        self.targetAccepted = targetAccepted
        self.collectionAuthorized = collectionAuthorized
        self.alertsSubscribed = alertsSubscribed
    }

    private enum CodingKeys: String, CodingKey {
        case uiVisible = "ui_visible"
        case targetAccepted = "target_accepted"
        case collectionAuthorized = "collection_authorized"
        case alertsSubscribed = "alerts_subscribed"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.uiVisible = c.decodeLossy(Bool.self, forKey: .uiVisible, default: true)
        self.targetAccepted = c.decodeLossy(Bool.self, forKey: .targetAccepted, default: false)
        self.collectionAuthorized = c.decodeLossy(Bool.self, forKey: .collectionAuthorized, default: false)
        self.alertsSubscribed = c.decodeLossy(Bool.self, forKey: .alertsSubscribed, default: false)
    }
}

public struct DirectionOKRCollectionBinding: Decodable, Equatable, Sendable {
    public let state: DirectionOKRBindingState
    public let nextRunAt: Date?
    public let lastAttemptAt: Date?
    public let lastMeasuredAt: Date?

    private enum CodingKeys: String, CodingKey {
        case state
        case nextRunAt = "next_run_at"
        case lastAttemptAt = "last_attempt_at"
        case lastMeasuredAt = "last_measured_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.state = try c.decode(DirectionOKRBindingState.self, forKey: .state)
        self.nextRunAt = decodeOptionalOKRDate(from: c, forKey: .nextRunAt)
        self.lastAttemptAt = decodeOptionalOKRDate(from: c, forKey: .lastAttemptAt)
        self.lastMeasuredAt = decodeOptionalOKRDate(from: c, forKey: .lastMeasuredAt)
    }
}

public struct DirectionOKRCycle: Decodable, Equatable, Sendable {
    public let id: String
    public let directionID: String
    public let tenureID: String
    public let title: String
    public let objective: String?
    public let phase: DirectionOKRCyclePhase
    public let periodStart: Date?
    public let periodEnd: Date?
    public let status: DirectionOKRCycleStatus
    public let revision: UInt64?

    private enum CodingKeys: String, CodingKey {
        case id
        case directionID = "direction_id"
        case tenureID = "tenure_id"
        case title
        case objective
        case phase
        case periodStart = "period_start"
        case periodEnd = "period_end"
        case status
        case revision
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.id = try c.decode(String.self, forKey: .id)
        self.directionID = c.decodeLossy(String.self, forKey: .directionID, default: "")
        self.tenureID = c.decodeLossy(String.self, forKey: .tenureID, default: "")
        self.title = try c.decode(String.self, forKey: .title)
        self.objective = c.decodeLossyIfPresent(String.self, forKey: .objective)
        self.phase = try c.decode(DirectionOKRCyclePhase.self, forKey: .phase)
        self.periodStart = decodeOptionalOKRDate(from: c, forKey: .periodStart)
        self.periodEnd = decodeOptionalOKRDate(from: c, forKey: .periodEnd)
        self.status = try c.decode(DirectionOKRCycleStatus.self, forKey: .status)
        self.revision = c.decodeLossyIfPresent(UInt64.self, forKey: .revision)
    }
}

public struct DirectionOKRCycleSnapshot: Decodable, Equatable, Sendable {
    public let cycle: DirectionOKRCycle
    public let metrics: [DirectionOKRMetricSpec]
    public let revision: UInt64
    public let updatedAt: Date?

    private enum CodingKeys: String, CodingKey {
        case cycle
        case metrics
        case revision
        case updatedAt = "updated_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.cycle = try c.decode(DirectionOKRCycle.self, forKey: .cycle)
        self.metrics = c.decodeLossy([DirectionOKRMetricSpec].self, forKey: .metrics, default: [])
        self.revision = c.decodeLossy(UInt64.self, forKey: .revision, default: 0)
        self.updatedAt = decodeOptionalOKRDate(from: c, forKey: .updatedAt)
    }
}

public struct DirectionOKRMetricSpec: Decodable, Equatable, Identifiable, Sendable {
    public let id: String
    public let directionID: String
    public let title: String
    public let unit: String?
    public let statistic: String?
    public let direction: DirectionOKRMetricDirection
    public let baseline: Double?
    public let target: Double?
    public let budgetLimit: Double?
    public let definitionVersion: String

    private enum CodingKeys: String, CodingKey {
        case id
        case directionID = "direction_id"
        case title
        case unit
        case statistic
        case direction
        case baseline
        case target
        case budgetLimit = "budget_limit"
        case definitionVersion = "definition_version"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.id = try c.decode(String.self, forKey: .id)
        self.directionID = c.decodeLossy(String.self, forKey: .directionID, default: "")
        self.title = try c.decode(String.self, forKey: .title)
        self.unit = c.decodeLossyIfPresent(String.self, forKey: .unit)
        self.statistic = c.decodeLossyIfPresent(String.self, forKey: .statistic)
        self.direction = c.decodeLossy(DirectionOKRMetricDirection.self, forKey: .direction, default: .higherIsBetter)
        self.baseline = c.decodeLossyIfPresent(Double.self, forKey: .baseline)
        self.target = c.decodeLossyIfPresent(Double.self, forKey: .target)
        self.budgetLimit = c.decodeLossyIfPresent(Double.self, forKey: .budgetLimit)
        self.definitionVersion = c.decodeLossy(String.self, forKey: .definitionVersion, default: "")
    }
}

public struct DirectionOKRMetricSeries: Decodable, Equatable, Identifiable, Sendable {
    public let id: String
    public let metricID: String
    public let envFingerprint: String
    public let role: DirectionOKRSeriesRole
    public let baselineObservationID: String?

    private enum CodingKeys: String, CodingKey {
        case id
        case metricID = "metric_id"
        case envFingerprint = "env_fingerprint"
        case role
        case baselineObservationID = "baseline_observation_id"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.id = try c.decode(String.self, forKey: .id)
        self.metricID = c.decodeLossy(String.self, forKey: .metricID, default: "")
        self.envFingerprint = c.decodeLossy(String.self, forKey: .envFingerprint, default: "")
        self.role = c.decodeLossy(DirectionOKRSeriesRole.self, forKey: .role, default: .primary)
        self.baselineObservationID = c.decodeLossyIfPresent(String.self, forKey: .baselineObservationID)
    }
}

/// Authoritative server-computed series reconciliation. Clients render these values directly
/// and never recompute business completion rates from fact rows.
public struct DirectionOKRSeriesState: Decodable, Equatable, Sendable {
    public let series: DirectionOKRMetricSeries
    public let baseline: Double
    public let current: Double?
    public let netChange: Double?
    public let verifiedSelf: Double
    public let verifiedExternal: Double
    public let unverified: Double
    public let progressRatio: Double?
    public let changeRate: Double?
    public let measurementTrust: DirectionOKRMeasurementTrust
    public let targetStatus: DirectionOKRTargetStatus
    public let budgetStatus: DirectionOKRBudgetStatus
    public let budgetAnomaly: DirectionOKRBudgetAnomaly?
    public let changeSignificance: DirectionOKRChangeSignificance
    public let attributionStatus: DirectionOKRAttributionStatus
    public let baselineObservationID: String?
    public let currentObservationID: String?
    public let lastMeasuredAt: Date?
    public let freshnessState: DirectionOKRFreshnessState?
    public let collectionState: DirectionOKRCollectionState?
    public let updatedAt: Date?

    /// True only when the series carries a real current measurement rather than an absent value
    /// (or an older server's baseline/zero fallback, including definition-migration fallbacks
    /// without a backing current observation).
    public var hasCurrentMeasurement: Bool {
        guard let current, current.isFinite else { return false }
        if measurementTrust == .missing || targetStatus == .noMeasurement || targetStatus == .noBaseline {
            return false
        }
        if (measurementTrust == .untrusted || measurementTrust == .definitionChanged) &&
            (currentObservationID == nil || currentObservationID?.isEmpty == true) {
            return false
        }
        return true
    }

    private enum CodingKeys: String, CodingKey {
        case series
        case baseline
        case current
        case netChange = "net_change"
        case verifiedSelf = "verified_self"
        case verifiedExternal = "verified_external"
        case unverified
        case progressRatio = "progress_ratio"
        case changeRate = "change_rate"
        case measurementTrust = "measurement_trust"
        case targetStatus = "target_status"
        case budgetStatus = "budget_status"
        case budgetAnomaly = "budget_anomaly"
        case changeSignificance = "change_significance"
        case attributionStatus = "attribution_status"
        case baselineObservationID = "baseline_observation_id"
        case currentObservationID = "current_observation_id"
        case lastMeasuredAt = "last_measured_at"
        case freshnessState = "freshness_state"
        case collectionState = "collection_state"
        case updatedAt = "updated_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.series = try c.decode(DirectionOKRMetricSeries.self, forKey: .series)
        self.baseline = c.decodeLossy(Double.self, forKey: .baseline, default: 0)
        self.current = c.decodeLossyIfPresent(Double.self, forKey: .current)
        self.netChange = c.decodeLossyIfPresent(Double.self, forKey: .netChange)
        self.verifiedSelf = c.decodeLossy(Double.self, forKey: .verifiedSelf, default: 0)
        self.verifiedExternal = c.decodeLossy(Double.self, forKey: .verifiedExternal, default: 0)
        self.unverified = c.decodeLossy(Double.self, forKey: .unverified, default: 0)
        self.progressRatio = c.decodeLossyIfPresent(Double.self, forKey: .progressRatio)
        self.changeRate = c.decodeLossyIfPresent(Double.self, forKey: .changeRate)
        self.measurementTrust = c.decodeLossy(DirectionOKRMeasurementTrust.self, forKey: .measurementTrust, default: .missing)
        self.targetStatus = c.decodeLossy(DirectionOKRTargetStatus.self, forKey: .targetStatus, default: .notConfigured)
        self.budgetStatus = c.decodeLossy(DirectionOKRBudgetStatus.self, forKey: .budgetStatus, default: .notConfigured)
        self.budgetAnomaly = c.decodeLossyIfPresent(DirectionOKRBudgetAnomaly.self, forKey: .budgetAnomaly)
        self.changeSignificance = c.decodeLossy(DirectionOKRChangeSignificance.self, forKey: .changeSignificance, default: .observing)
        self.attributionStatus = c.decodeLossy(DirectionOKRAttributionStatus.self, forKey: .attributionStatus, default: .none)
        self.baselineObservationID = NonEmptyString.normalize(c.decodeLossyIfPresent(String.self, forKey: .baselineObservationID))
        self.currentObservationID = NonEmptyString.normalize(c.decodeLossyIfPresent(String.self, forKey: .currentObservationID))
        self.lastMeasuredAt = decodeOptionalOKRDate(from: c, forKey: .lastMeasuredAt)
        self.freshnessState = c.decodeLossyIfPresent(DirectionOKRFreshnessState.self, forKey: .freshnessState)
        self.collectionState = c.decodeLossyIfPresent(DirectionOKRCollectionState.self, forKey: .collectionState)
        self.updatedAt = decodeOptionalOKRDate(from: c, forKey: .updatedAt)
    }
}

public struct DirectionOKRMetricBoard: Decodable, Equatable, Identifiable, Sendable {
    public let metric: DirectionOKRMetricSpec
    @NonEmptyString public private(set) var primarySeriesID: String? = nil
    @DefaultEmpty public private(set) var series: [DirectionOKRSeriesState] = []

    public var id: String { metric.id }

    /// Picks the primary comparable series matching `primary_series_id`, then `.primary` role, else first.
    public var primarySeries: DirectionOKRSeriesState? {
        if let primarySeriesID,
           let exact = series.first(where: { $0.series.id == primarySeriesID }) {
            return exact
        }
        return series.first(where: { $0.series.role == .primary }) ?? series.first
    }

    private enum CodingKeys: String, CodingKey {
        case metric
        case primarySeriesID = "primary_series_id"
        case series
    }
}

public struct DirectionOKRPresentationView: Decodable, Equatable, Sendable {
    public let status: DirectionOKRPresentationStatus
    public let reason: String?
    public let layoutRevision: UInt64?
    public let schemaVersion: String?
    public let contractFingerprint: String?
    public let observationID: String?
    public let factDigest: String?
    public let measuredAt: Date?
    public let freshnessState: DirectionOKRFreshnessState?
    public let kind: DirectionOKRPresentationKind?
    public let page: Int?
    public let pageSize: Int?
    public let totalRows: Int?
    public let hasMore: Bool?
    public let view: ExtensionView?
    public let rawView: JSONValue?

    public init(
        status: DirectionOKRPresentationStatus,
        reason: String? = nil,
        layoutRevision: UInt64? = nil,
        schemaVersion: String? = nil,
        contractFingerprint: String? = nil,
        observationID: String? = nil,
        factDigest: String? = nil,
        measuredAt: Date? = nil,
        freshnessState: DirectionOKRFreshnessState? = nil,
        kind: DirectionOKRPresentationKind? = nil,
        page: Int? = nil,
        pageSize: Int? = nil,
        totalRows: Int? = nil,
        hasMore: Bool? = nil,
        view: ExtensionView? = nil,
        rawView: JSONValue? = nil
    ) {
        self.status = status
        self.reason = reason
        self.layoutRevision = layoutRevision
        self.schemaVersion = schemaVersion
        self.contractFingerprint = contractFingerprint
        self.observationID = observationID
        self.factDigest = factDigest
        self.measuredAt = measuredAt
        self.freshnessState = freshnessState
        self.kind = kind
        self.page = page
        self.pageSize = pageSize
        self.totalRows = totalRows
        self.hasMore = hasMore
        self.view = view
        self.rawView = rawView
    }

    private enum CodingKeys: String, CodingKey {
        case status
        case reason
        case layoutRevision = "layout_revision"
        case schemaVersion = "schema_version"
        case contractFingerprint = "contract_fingerprint"
        case observationID = "observation_id"
        case factDigest = "fact_digest"
        case measuredAt = "measured_at"
        case freshnessState = "freshness_state"
        case kind
        case page
        case pageSize = "page_size"
        case totalRows = "total_rows"
        case hasMore = "has_more"
        case view
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.status = try c.decode(DirectionOKRPresentationStatus.self, forKey: .status)
        self.reason = NonEmptyString.normalize(c.decodeLossyIfPresent(String.self, forKey: .reason))
        let rev = c.decodeLossyIfPresent(UInt64.self, forKey: .layoutRevision)
        self.layoutRevision = (rev ?? 0) > 0 ? rev : nil
        self.schemaVersion = NonEmptyString.normalize(c.decodeLossyIfPresent(String.self, forKey: .schemaVersion))
        self.contractFingerprint = NonEmptyString.normalize(c.decodeLossyIfPresent(String.self, forKey: .contractFingerprint))
        self.observationID = NonEmptyString.normalize(c.decodeLossyIfPresent(String.self, forKey: .observationID))
        self.factDigest = NonEmptyString.normalize(c.decodeLossyIfPresent(String.self, forKey: .factDigest))
        self.measuredAt = decodeOptionalOKRDate(from: c, forKey: .measuredAt)
        self.freshnessState = c.decodeLossyIfPresent(DirectionOKRFreshnessState.self, forKey: .freshnessState)
        self.kind = c.decodeLossyIfPresent(DirectionOKRPresentationKind.self, forKey: .kind)
        if let rawPage = c.decodeLossyIfPresent(Int.self, forKey: .page), rawPage >= 1 {
            self.page = rawPage
        } else {
            self.page = nil
        }
        if let rawPageSize = c.decodeLossyIfPresent(Int.self, forKey: .pageSize), rawPageSize >= 1 {
            self.pageSize = rawPageSize
        } else {
            self.pageSize = nil
        }
        if let rawTotalRows = c.decodeLossyIfPresent(Int.self, forKey: .totalRows), rawTotalRows >= 0 {
            self.totalRows = rawTotalRows
        } else {
            self.totalRows = nil
        }
        self.hasMore = c.decodeLossyIfPresent(Bool.self, forKey: .hasMore)

        // Decode `view` whether emitted as a nested JSON object or as an encoded JSON string.
        let decodedRaw: JSONValue?
        if let rawValue = c.decodeLossyIfPresent(JSONValue.self, forKey: .view) {
            switch rawValue {
            case .object:
                decodedRaw = rawValue
            case .string(let jsonString):
                if let data = jsonString.data(using: .utf8),
                   let parsed = try? JSON.plainDecoder.decode(JSONValue.self, from: data),
                   case .object = parsed {
                    decodedRaw = parsed
                } else {
                    decodedRaw = nil
                }
            default:
                decodedRaw = nil
            }
        } else {
            decodedRaw = nil
        }
        self.rawView = decodedRaw
        if let decodedRaw,
           let encoded = try? JSON.plainEncoder.encode(decodedRaw),
           let parsedView = try? JSON.plainDecoder.decode(ExtensionView.self, from: encoded) {
            self.view = parsedView
        } else {
            self.view = nil
        }
    }
}

public struct DirectionOKRBoard: Decodable, Equatable, Sendable {
    public let directionID: String
    public let tenureID: String
    public let controls: DirectionOKRControls
    public let controlsRevision: UInt64
    public let collectionBinding: DirectionOKRCollectionBinding?
    public let cycle: DirectionOKRCycleSnapshot?
    public let metrics: [DirectionOKRMetricBoard]
    public let presentation: DirectionOKRPresentationView?

    private enum CodingKeys: String, CodingKey {
        case directionID = "direction_id"
        case tenureID = "tenure_id"
        case controls
        case controlsRevision = "controls_revision"
        case collectionBinding = "collection_binding"
        case cycle
        case metrics
        case presentation
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.directionID = c.decodeLossy(String.self, forKey: .directionID, default: "")
        self.tenureID = c.decodeLossy(String.self, forKey: .tenureID, default: "")
        self.controls = c.decodeLossy(DirectionOKRControls.self, forKey: .controls, default: DirectionOKRControls())
        self.controlsRevision = c.decodeLossy(UInt64.self, forKey: .controlsRevision, default: 0)
        self.collectionBinding = c.decodeLossyIfPresent(DirectionOKRCollectionBinding.self, forKey: .collectionBinding)
        self.cycle = c.decodeLossyIfPresent(DirectionOKRCycleSnapshot.self, forKey: .cycle)
        self.metrics = c.decodeLossy([DirectionOKRMetricBoard].self, forKey: .metrics, default: [])
        self.presentation = c.decodeLossyIfPresent(DirectionOKRPresentationView.self, forKey: .presentation)
    }

    /// True when the board carries a cycle, at least one metric, or an active/meaningful presentation.
    public var hasDisplayableContent: Bool {
        guard controls.uiVisible else { return false }
        if cycle != nil || !metrics.isEmpty { return true }
        if let presentation, presentation.status != .unconfigured { return true }
        return false
    }
}

// MARK: - Pagination Anchor & Drift Detection

public struct DirectionOKRPresentationAnchor: Equatable, Sendable {
    public let observationID: String
    public let factDigest: String
    public let layoutRevision: UInt64
    public let contractFingerprint: String

    public init(
        observationID: String,
        factDigest: String,
        layoutRevision: UInt64,
        contractFingerprint: String
    ) {
        self.observationID = observationID
        self.factDigest = factDigest
        self.layoutRevision = layoutRevision
        self.contractFingerprint = contractFingerprint
    }

    public static func extract(from presentation: DirectionOKRPresentationView?) -> Self? {
        guard let presentation, presentation.status == .active else { return nil }
        let obs = presentation.observationID ?? ""
        let digest = presentation.factDigest ?? ""
        let rev = presentation.layoutRevision ?? 0
        let fp = presentation.contractFingerprint ?? ""
        guard !obs.isEmpty || !digest.isEmpty || rev > 0 || !fp.isEmpty else { return nil }
        return Self(observationID: obs, factDigest: digest, layoutRevision: rev, contractFingerprint: fp)
    }
}

public enum DirectionOKRPresentationDrift: Equatable, Sendable {
    case snapshotChanged
    case layoutChanged

    public static func detect(
        anchor: DirectionOKRPresentationAnchor?,
        incoming: DirectionOKRPresentationView?
    ) -> Self? {
        guard let anchor, let incoming else { return nil }
        if incoming.status == .contractChanged { return .layoutChanged }
        if incoming.status == .coherenceConflict { return .snapshotChanged }
        guard incoming.status == .active else { return nil }

        if anchor.layoutRevision > 0,
           let incomingRev = incoming.layoutRevision,
           incomingRev != anchor.layoutRevision {
            return .layoutChanged
        }
        if !anchor.contractFingerprint.isEmpty,
           let incomingFP = incoming.contractFingerprint,
           incomingFP != anchor.contractFingerprint {
            return .layoutChanged
        }
        if !anchor.observationID.isEmpty,
           let incomingObs = incoming.observationID,
           incomingObs != anchor.observationID {
            return .snapshotChanged
        }
        if !anchor.factDigest.isEmpty,
           let incomingDigest = incoming.factDigest,
           incomingDigest != anchor.factDigest {
            return .snapshotChanged
        }
        return nil
    }
}

public struct DirectionOKRPresentationPageRange: Equatable, Sendable {
    public let page: Int
    public let pageSize: Int
    public let totalRows: Int
    public let totalPages: Int
    public let startRow: Int
    public let endRow: Int
    public let isCompleteScope: Bool
    public let hasPrev: Bool
    public let hasNext: Bool

    public static func compute(from presentation: DirectionOKRPresentationView) -> Self {
        let page = max(1, presentation.page ?? 1)
        let pageSize = max(1, presentation.pageSize ?? 1)
        let totalRows = max(0, presentation.totalRows ?? 0)
        let totalPages = totalRows > 0 ? max(1, (totalRows + pageSize - 1) / pageSize) : 1
        let startRow = totalRows > 0 ? min(totalRows, (page - 1) * pageSize + 1) : 0
        let endRow = totalRows > 0 ? min(totalRows, startRow + pageSize - 1) : 0
        let hasPrev = page > 1
        let hasNext = (presentation.hasMore == true) || (totalRows > 0 && endRow < totalRows)
        let isCompleteScope = totalRows > 0 && startRow == 1 && endRow == totalRows && !hasNext
        return Self(
            page: page,
            pageSize: pageSize,
            totalRows: totalRows,
            totalPages: totalPages,
            startRow: startRow,
            endRow: endRow,
            isCompleteScope: isCompleteScope,
            hasPrev: hasPrev,
            hasNext: hasNext
        )
    }
}

// MARK: - Whole-View Atomic Degradation Validator

public enum DirectionOKRPresentationDegradeReason: Equatable, Sendable {
    case missingView
    case forbiddenActiveContent
    case unsupportedComponent
    case emptyRenderableContent
}

public enum DirectionOKRPresentationRenderDecision: Equatable, Sendable {
    case render(ExtensionView)
    case fallbackText(String, reason: DirectionOKRPresentationDegradeReason)
    case nativeHeaderOnly(reason: DirectionOKRPresentationDegradeReason)
}

/// Validates a server-projected OKR `ExtensionView` as an atomic unit before handing it to
/// `ExtensionEvidenceView`. If any visible component is unknown/unsupported/dropped, or any
/// malformed section or active/expression key is present, the entire view degrades atomically
/// to its plain-text `fallback` or to the native scalar header.
public enum DirectionOKRPresentationValidator {
    private static let maxDepth = 32
    private static let maxFallbackCharacters = 2000

    private static let forbiddenActiveKeys: Set<String> = [
        "__proto__", "constructor", "prototype", "$expr", "action", "actions", "model",
        "pages", "push", "pop", "set", "button", "buttons", "control", "expand", "load",
        "comment", "reply", "context", "mark_viewed", "draft", "navigate", "line_url",
    ]

    private static let supportedEvidenceTypes: Set<String> = [
        "text", "markdown", "table", "chart", "stat_grid", "cell_strip", "matrix_grid",
        "diagram", "formula", "metric", "progress", "loading", "header", "row", "empty",
        "code", "breadcrumb", "image", "grid", "carousel", "graph",
    ]

    public static func evaluate(_ presentation: DirectionOKRPresentationView?) -> DirectionOKRPresentationRenderDecision {
        guard let presentation, presentation.status == .active else {
            return .nativeHeaderOnly(reason: .missingView)
        }
        return evaluate(view: presentation.view, rawView: presentation.rawView)
    }

    public static func evaluate(
        view: ExtensionView?,
        rawView: JSONValue?
    ) -> DirectionOKRPresentationRenderDecision {
        let fallback = normalizedFallback(view: view, rawView: rawView)

        func degrade(_ reason: DirectionOKRPresentationDegradeReason) -> DirectionOKRPresentationRenderDecision {
            if let fallback {
                return .fallbackText(fallback, reason: reason)
            }
            return .nativeHeaderOnly(reason: reason)
        }

        guard let rawView, case .object(let root) = rawView else {
            return degrade(.missingView)
        }
        guard isSafeStaticData(rawView, depth: 0) else {
            return degrade(.forbiddenActiveContent)
        }
        guard case .array(let rawSections)? = root["sections"] else {
            return degrade(.unsupportedComponent)
        }

        var expectedVisibleItems = 0
        for rawSection in rawSections {
            guard case .object(let sectionObj) = rawSection,
                  case .array(let rawItems)? = sectionObj["items"] else {
                // Fail closed even for malformed hidden sections (matches Web ContextViewBody).
                return degrade(.unsupportedComponent)
            }
            if case .bool(false)? = sectionObj["visible"] {
                continue
            }
            for rawItem in rawItems {
                guard case .object(let itemObj) = rawItem else {
                    return degrade(.unsupportedComponent)
                }
                if case .bool(false)? = itemObj["visible"] {
                    continue
                }
                guard case .string(let typeName)? = itemObj["type"],
                      supportedEvidenceTypes.contains(typeName) else {
                    return degrade(.unsupportedComponent)
                }
                expectedVisibleItems += 1
            }
        }

        guard expectedVisibleItems > 0, var decoded = view else {
            return degrade(.emptyRenderableContent)
        }

        var renderedVisibleItems = 0
        for section in decoded.sections {
            guard ExtensionVisibility.shows(section.visible, model: [:]) else { continue }
            for item in section.items {
                guard ExtensionVisibility.shows(item.visibility, model: [:]) else { continue }
                guard isRenderableEvidenceComponent(item) else {
                    return degrade(.unsupportedComponent)
                }
                renderedVisibleItems += 1
            }
        }

        guard renderedVisibleItems == expectedVisibleItems, renderedVisibleItems > 0 else {
            return degrade(.unsupportedComponent)
        }

        // Avoid repeating an identical heading when a single-section projection mirrors `view.title`.
        if let rootTitle = decoded.title, !rootTitle.isEmpty,
           decoded.sections.count == 1,
           decoded.sections[0].title == rootTitle {
            decoded.sections[0].title = nil
        }
        return .render(decoded)
    }

    private static func normalizedFallback(view: ExtensionView?, rawView: JSONValue?) -> String? {
        let candidate: String?
        if let rawView, case .object(let root) = rawView, case .string(let rawFallback)? = root["fallback"] {
            candidate = rawFallback
        } else {
            candidate = view?.fallback
        }
        guard let trimmed = candidate?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        if trimmed.count <= maxFallbackCharacters {
            return trimmed
        }
        return String(trimmed.prefix(maxFallbackCharacters))
    }

    private static func isSafeStaticData(_ value: JSONValue, depth: Int) -> Bool {
        guard depth <= maxDepth else { return false }
        switch value {
        case .null, .bool, .string:
            return true
        case .number(let n):
            return n.isFinite
        case .array(let items):
            return items.allSatisfy { isSafeStaticData($0, depth: depth + 1) }
        case .object(let dict):
            for (key, entry) in dict {
                if forbiddenActiveKeys.contains(key.lowercased()) {
                    return false
                }
                if !isSafeStaticData(entry, depth: depth + 1) {
                    return false
                }
            }
            return true
        }
    }

    /// Mirrors `ExtensionEvidenceView.displayItem(_:)` so any item that would be dropped
    /// triggers atomic whole-view degradation instead of partial rendering.
    private static func isRenderableEvidenceComponent(_ item: ExtensionComponent) -> Bool {
        switch item {
        case .text(let text): return !text.text.isEmpty
        case .markdown(let markdown): return !markdown.text.isEmpty
        case .table(let table): return !table.columns.isEmpty
        case .chart(let chart): return !chart.series.isEmpty
        case .statGrid(let grid): return !grid.stats.isEmpty
        case .cellStrip(let strip): return !strip.cells.isEmpty
        case .matrixGrid(let matrix): return !matrix.cells.isEmpty
        case .diagram(let diagram): return !diagram.nodes.isEmpty
        case .formula(let formula): return !formula.terms.isEmpty
        case .metric, .progress, .loading, .header, .row, .empty, .code, .breadcrumb, .image:
            return true
        case .grid(let grid): return !grid.tiles.isEmpty
        case .carousel(let carousel): return !carousel.tiles.isEmpty
        case .graph(let graph): return graph.nodes.contains(where: { !$0.id.isEmpty })
        case .button, .link, .field, .divider, .segmented, .html, .fileTree, .diff, .commentThread,
             .composer, .scene, .map, .controlBar, .unknown:
            return false
        }
    }
}

// MARK: - Internal Helpers

private func decodeOptionalOKRDate<K: CodingKey>(
    from container: KeyedDecodingContainer<K>,
    forKey key: K
) -> Date? {
    guard let raw = container.decodeLossyIfPresent(String.self, forKey: key),
          let trimmed = NonEmptyString.normalize(raw),
          let date = JSON.parseDate(trimmed) else {
        return nil
    }
    // Go's encoding/json emits "0001-01-01T00:00:00Z" for zero time.Time with omitempty.
    if date.timeIntervalSince1970 < -62_000_000_000 {
        return nil
    }
    return date
}
