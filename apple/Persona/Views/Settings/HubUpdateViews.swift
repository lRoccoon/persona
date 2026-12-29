import BeautifulUI
import PersonaWire
import SwiftUI

/// What the hub page needs from the app: the hub, error reporting, and where the status lives for the rest of the app
/// (AppModel.hubUpdate: the line over the Agents list, the connection title). Tests pass a FakeHub's client.
struct HubUpdateDeps {
    var api: () -> APIClient?
    var report: (Error) -> Void
    var publish: (HubUpdateStatus) -> Void

    static var live: HubUpdateDeps {
        let model = AppModel.shared
        return HubUpdateDeps(api: { model.api }, report: { model.show($0) }, publish: { s in if model.hubUpdate != s { model.hubUpdate = s } })
    }
}

/// Settings › hub (docs/operations/hub-update.md「In the App」): the hub's version and channel, checking for and installing a release,
/// what an update waits for, turning auto-update on and off, and the history.
@Observable final class HubUpdateModel {
    struct ClientCompatConfirmation: Equatable, Identifiable {
        var status: HubUpdateStatus
        var token: String
        var now: Bool
        var target: String?
        var partition: HubUpdatePresentation.AffectedClientPartition
        var summary: String
        var selfLockWarning: String?
        var affectsInitiatingClient: Bool { selfLockWarning != nil }
        var id: String { token }

        init(status: HubUpdateStatus, token: String, now: Bool, target: String?) {
            self.status = status
            self.token = token
            self.now = now
            self.target = target
            let upgrade = status.upgrade
            self.partition = HubUpdatePresentation.partitionAffectedClients(upgrade?.affectedClients ?? [])
            self.summary = HubUpdatePresentation.clientCompatSummary(
                newlyIncompatible: upgrade?.newlyIncompatibleCount ?? 0,
                previouslyIncompatible: upgrade?.previouslyIncompatibleCount ?? 0
            )
            self.selfLockWarning = HubUpdatePresentation.initiatingClientLockoutWarning(for: status)
        }
    }

    private(set) var status: HubUpdateStatus?
    private(set) var latestNotes: String?
    private(set) var affectedClientsPartition = HubUpdatePresentation.AffectedClientPartition(visible: [], collapsed: [])
    private(set) var riskBanner: HubUpdatePresentation.UpgradeRiskBanner?
    private(set) var history: [HubUpdateRecord] = []
    private(set) var loaded = false
    /// The hub predates updates in the app (no /api/v1/hub/update).
    private(set) var unsupported = false
    private(set) var checking = false
    private(set) var savingSource = false
    private(set) var savingHideNotice = false
    private(set) var pendingClientCompat: ClientCompatConfirmation?
    private(set) var confirmingClientCompat = false
    var cancelling: Bool { cancelInFlight || status?.cancelling == true }
    private(set) var error: String?
    private var cancelInFlight = false
    @ObservationIgnored private let deps: HubUpdateDeps
    @ObservationIgnored private var checkSeq = 0
    @ObservationIgnored private var checkTask: Task<HubUpdateStatus, Error>?
    /// A status applied while a request is in flight takes precedence over its reply.
    @ObservationIgnored private var statusRevision = 0
    /// Monotonic tag for history writes: a slower, earlier GET must not overwrite a newer reload's snapshot.
    @ObservationIgnored private var historyGeneration = 0

    init(deps: HubUpdateDeps = .live) { self.deps = deps }

    /// Said when the version could not be read for a timeout or no network: `shown` is nil for those, and the page
    /// had nothing else to show in their place, spinning for good (#3484).
    static var unreachable: String { String(localized: "Can't reach the hub to read its version") }
    static var noHub: String { String(localized: "Not connected to a hub yet") }

    func load() async {
        guard let api = deps.api() else {
            if status == nil { error = Self.noHub }
            loaded = true
            return
        }
        // Claim this load's write generation before the requests fly; a finished status below makes reloadHistory
        // claim a newer one, so a delayed inline snapshot is dropped instead of covering the fresher reload.
        let gen = historyGeneration + 1
        historyGeneration = gen
        let revision = statusRevision
        // Status and history are independent GETs: issue both at once instead of making history wait for status.
        async let respStatus = api.hubUpdate()
        // try? here (not on respStatus): only the status request's 404 may mark the hub unsupported, never history's.
        async let respHistory = (try? api.hubUpdateHistory()) ?? []
        do {
            // apply before assigning history, as before: it may spawn reloadHistory, which claims the last word.
            let fetched = try await respStatus
            if revision == statusRevision { apply(fetched) }
            let h = await respHistory
            if gen == historyGeneration { history = h }
            error = nil
        } catch let e as APIError where e.status == 404 {
            if revision == statusRevision { unsupported = true }
        } catch {
            if revision == statusRevision && !error.isCancellation {
                self.error = error.shown ?? (status == nil ? Self.unreachable : self.error)
            }
        }
        loaded = true
    }

    /// A newer status (from a request here, or the `hub_update` event).
    func apply(_ s: HubUpdateStatus, fromEvent: Bool = false) {
        let next = fromEvent ? (status?.mergingRedactedEvent(s) ?? s) : s
        let finished = status?.state != next.state && (["updated", "rolled_back", "failed"].contains(next.state) ||
            (next.state == "idle" && status?.working == true))
        let needsAuthorizedDetails = fromEvent && next.hasClientCompatWarning && next.upgrade?.affectedClients.isEmpty == true
        statusRevision += 1
        status = next
        latestNotes = HubUpdatePresentation.releaseNotes(for: next)
        affectedClientsPartition = HubUpdatePresentation.partitionAffectedClients(next.upgrade?.affectedClients ?? [])
        riskBanner = HubUpdatePresentation.upgradeRiskBanner(for: next)
        if next.isHardBlocked || !next.hasClientCompatWarning {
            pendingClientCompat = nil
        }
        deps.publish(next)
        if finished { Task { await reloadHistory() } }
        if needsAuthorizedDetails { Task { await load() } }
    }

    private func reloadHistory() async {
        guard let api = deps.api() else { return }
        let gen = historyGeneration + 1
        historyGeneration = gen
        if let h = try? await api.hubUpdateHistory(), gen == historyGeneration { history = h }
    }

    func check(preview: Bool = false, expectedSource: String? = nil) async {
        guard !savingSource, let api = deps.api() else { return }
        let expectedSource = expectedSource ?? status.map { $0.source ?? "release" }
        supersedeCheck()
        let seq = checkSeq
        checking = true
        let task = Task { try await api.checkHubUpdate(preview: preview) }
        checkTask = task
        defer {
            if checkSeq == seq {
                checkTask = nil
                checking = false
            }
        }
        do {
            let next = try await withTaskCancellationHandler { try await task.value } onCancel: { task.cancel() }
            try Task.checkCancellation()
            guard checkSeq == seq else { return }
            if let expectedSource, (status?.source ?? "release") != expectedSource || (next.source ?? "release") != expectedSource { return }
            if status?.working == true && !next.working { return }
            apply(next)
        } catch {
            if !error.isCancellation && checkSeq == seq && (expectedSource == nil || expectedSource == (status?.source ?? "release")) {
                deps.report(error)
            }
        }
    }

    fileprivate func supersedeCheck() {
        checkSeq += 1
        checkTask?.cancel()
        checkTask = nil
        checking = false
    }

    /// Starts the update; `now` is the second confirmation's Update Now (it does not wait for idle).
    /// Returns `true` when the update started, `false` on a 409 compatibility conflict, hard block, or error.
    @discardableResult
    func update(now: Bool) async -> Bool {
        guard !savingSource, status?.isHardBlocked != true, let api = deps.api() else { return false }
        supersedeCheck()
        let revision = statusRevision
        let target = !now && status?.isWebDevSource == true && status?.supportsPreview == true ? "latest" : nil
        do {
            switch try await api.beginHubUpdate(now: now, target: target) {
            case .started(let next):
                pendingClientCompat = nil
                if revision == statusRevision { apply(next) }
                return true
            case .conflict(let conflict):
                handleStartConflict(conflict, now: now, target: target)
                return false
            }
        } catch {
            deps.report(error)
            return false
        }
    }

    /// Retries `POST /api/v1/hub/update` carrying the one-time `confirm_client_compat` token after the user
    /// reviews the affected devices and explicitly chooses to upgrade the Hub anyway.
    func confirmClientCompatUpgrade() async {
        guard let pending = pendingClientCompat, !confirmingClientCompat, let api = deps.api() else { return }
        confirmingClientCompat = true
        defer { confirmingClientCompat = false }
        do {
            switch try await api.beginHubUpdate(now: pending.now, target: pending.target, confirmClientCompat: pending.token) {
            case .started(let next):
                pendingClientCompat = nil
                apply(next)
            case .conflict(let refreshed):
                handleStartConflict(refreshed, now: pending.now, target: pending.target)
            }
        } catch {
            deps.report(error)
        }
    }

    func dismissClientCompatConfirmation() {
        pendingClientCompat = nil
    }

    private func handleStartConflict(_ conflict: HubUpdateStatus, now: Bool, target: String?) {
        apply(conflict)
        if conflict.isHardBlocked {
            pendingClientCompat = nil
            return
        }
        if conflict.hasClientCompatWarning,
           let token = conflict.confirmClientCompat?.trimmingCharacters(in: .whitespacesAndNewlines),
           !token.isEmpty {
            pendingClientCompat = ClientCompatConfirmation(status: conflict, token: token, now: now, target: target)
        } else {
            pendingClientCompat = nil
        }
    }

    func cancel() async {
        guard !cancelling, let api = deps.api() else { return }
        cancelInFlight = true
        defer { cancelInFlight = false }
        let revision = statusRevision
        do {
            let next = try await api.cancelHubUpdate()
            if revision == statusRevision { apply(next) }
        } catch {
            deps.report(error)
            await load()
        }
    }

    func setAuto(_ on: Bool) async {
        guard let api = deps.api() else { return }
        do { apply(try await api.setHubUpdate(auto: on)) } catch { deps.report(error) }
    }

    func setHideUpdateNotice(_ hide: Bool) async {
        guard !savingHideNotice, let api = deps.api() else { return }
        savingHideNotice = true
        defer { savingHideNotice = false }
        do { apply(try await api.setHubUpdate(hideUpdateNotice: hide)) } catch { deps.report(error) }
    }

    func setSource(_ next: HubUpdateSource) async {
        guard !savingSource, let api = deps.api() else { return }
        supersedeCheck()
        let seq = checkSeq
        savingSource = true
        let updated: HubUpdateStatus
        do {
            defer { savingSource = false }
            updated = try await api.setHubUpdate(source: next)
            guard seq == checkSeq else { return }
            apply(updated)
        } catch {
            deps.report(error)
            return
        }
        if updated.shouldAutoCheckAfterSourceSwitch {
            await check(preview: true, expectedSource: updated.source ?? "release")
        }
    }

    func setBeta(_ on: Bool) async {
        await setSource(on ? .beta : .release)
    }

    /// 「自动更新已开启」 seen: not shown again.
    func noticeSeen() async {
        guard let api = deps.api() else { return }
        do { apply(try await api.setHubUpdate(noticeSeen: true)) } catch { deps.report(error) }
    }
}

/// Pure presentation helpers for `HubSettingsPage` (source picker options/disablement, web-dev metadata,
/// structured `development_progress` formatting, cancel state, and history badges).
enum HubUpdatePresentation {
    struct SourceOption: Equatable, Identifiable {
        var source: HubUpdateSource
        var title: String
        var isSelected: Bool
        var isEnabled: Bool
        var id: HubUpdateSource { source }
    }

    struct VersionMetadata: Equatable {
        var branch: String?
        var commit: String?
        var updatedText: String?
    }

    struct ProgressSummary: Equatable {
        var phaseTitle: String
        var stepTitle: String
        var stepCounter: String?
        var fraction: Double?
        var percentText: String?
        var detailLine: String?
        var elapsedText: String?
    }

    struct CancelAction: Equatable {
        var title: String
        var isDisabled: Bool
    }

    struct AffectedClientRow: Equatable, Identifiable {
        var id: String
        var title: String
        var detail: String?
        var statusText: String
        var online: Bool
        var previouslyIncompatible: Bool
        var collapsed: Bool
        var symbol: String
    }

    struct AffectedClientPartition: Equatable {
        var visible: [AffectedClientRow]
        var collapsed: [AffectedClientRow]
        var isEmpty: Bool { visible.isEmpty && collapsed.isEmpty }
    }

    struct UpgradeCheckRow: Equatable, Identifiable {
        var id: String
        var title: String
        var nextStep: String?
        var blocking: Bool
    }

    struct UpgradeRiskBanner: Equatable {
        enum Kind: Equatable { case hardBlock, clientCompatWarning }
        var kind: Kind
        var title: String
        var message: String
        var autoPausedMessage: String?
        var selfLockWarning: String? = nil
        var notes: String? = nil
        var checks: [UpgradeCheckRow]
    }

    static func releaseNotes(for status: HubUpdateStatus) -> String? {
        trimmedNonEmpty(status.latest?.notes)
    }

    static func initiatingClientLockoutWarning(for status: HubUpdateStatus) -> String? {
        guard status.affectsInitiatingClient else { return nil }
        return String(localized: "This device will disconnect after the upgrade and can't roll back. Update the Persona app on this device first.")
    }

    static func showsSourcePicker(_ status: HubUpdateStatus) -> Bool {
        status.source != nil && status.channel == "release"
    }

    static func sourceTitle(_ source: HubUpdateSource) -> String {
        switch source {
        case .release: String(localized: "Release")
        case .beta: String(localized: "Beta (prereleases)")
        case .webDev: String(localized: "Web development")
        }
    }

    static func sourceOptions(for status: HubUpdateStatus) -> [SourceOption] {
        var sources: [HubUpdateSource] = [.release, .beta]
        if status.development != nil { sources.append(.webDev) }
        let selected = status.updateSource
        return sources.map { source in
            let enabled = source == .webDev ? status.development?.configured == true : true
            return SourceOption(
                source: source,
                title: sourceTitle(source),
                isSelected: source == selected,
                isEnabled: enabled
            )
        }
    }

    static func isSourceSwitchDisabled(_ status: HubUpdateStatus, savingSource: Bool) -> Bool {
        status.working || savingSource
    }

    static func isCheckDisabled(_ status: HubUpdateStatus, checking: Bool, savingSource: Bool) -> Bool {
        checking || status.working || savingSource
    }

    static func isUpdateDisabled(_ status: HubUpdateStatus, savingSource: Bool) -> Bool {
        savingSource || status.working || status.isHardBlocked
    }

    /// Partitions affected devices so online devices come first, recently offline devices follow, and long-offline
    /// devices (`collapsed == true`) stay collapsed by default while remaining inspectable.
    static func partitionAffectedClients(_ clients: [HubUpdateStatus.AffectedClient], now: Date = AppClock.now) -> AffectedClientPartition {
        let sorted = clients.sorted { lhs, rhs in
            if lhs.online != rhs.online { return lhs.online && !rhs.online }
            if lhs.collapsed != rhs.collapsed { return !lhs.collapsed && rhs.collapsed }
            if lhs.lastSeen != rhs.lastSeen {
                return (lhs.lastSeen ?? .distantPast) > (rhs.lastSeen ?? .distantPast)
            }
            let leftName = trimmedNonEmpty(lhs.name) ?? trimmedNonEmpty(lhs.platform) ?? ""
            let rightName = trimmedNonEmpty(rhs.name) ?? trimmedNonEmpty(rhs.platform) ?? ""
            return leftName.localizedStandardCompare(rightName) == .orderedAscending
        }
        var seen: [String: Int] = [:]
        var visible: [AffectedClientRow] = []
        var collapsed: [AffectedClientRow] = []
        for client in sorted {
            let platformName = platformTitle(client.platform)
            let title = trimmedNonEmpty(client.name) ?? platformName ?? String(localized: "Unknown device")
            var detailParts: [String] = []
            if let platformName, title != platformName { detailParts.append(platformName) }
            if let version = clientVersionText(version: client.version, build: client.build) { detailParts.append(version) }
            let detail = detailParts.isEmpty ? nil : detailParts.joined(separator: " · ")
            let statusText: String = if client.online {
                String(localized: "Online")
            } else if let seenAt = client.lastSeen {
                String(localized: "Last seen \(WhenText.text(of: seenAt, now: now))")
            } else {
                String(localized: "Offline [Machine Entity be1b4f]")
            }
            let baseID = "\(title)|\(client.platform ?? "")|\(client.version ?? "")|\(client.build ?? "")|\(client.online)|\(Int(client.lastSeen?.timeIntervalSince1970 ?? 0))"
            let occurrence = seen[baseID, default: 0]
            seen[baseID] = occurrence + 1
            let row = AffectedClientRow(
                id: occurrence == 0 ? baseID : "\(baseID)#\(occurrence)",
                title: title,
                detail: detail,
                statusText: statusText,
                online: client.online,
                previouslyIncompatible: client.previouslyIncompatible,
                collapsed: !client.online && client.collapsed,
                symbol: platformSymbol(client.platform)
            )
            if row.collapsed {
                collapsed.append(row)
            } else {
                visible.append(row)
            }
        }
        return AffectedClientPartition(visible: visible, collapsed: collapsed)
    }

    static func upgradeRiskBanner(for status: HubUpdateStatus) -> UpgradeRiskBanner? {
        if status.isHardBlocked {
            let isRecovery = status.upgrade?.attempt?.phase == "recovery_blocked"
            let title = isRecovery ? String(localized: "Hub Needs Recovery") : String(localized: "Update Blocked")
            let checks = makeCheckRows(status.upgrade?.checks ?? [], blockingOnly: false)
            let message = trimmedNonEmpty(status.error)
                ?? (isRecovery
                    ? String(localized: "The Persona server has an unfinished update that needs recovery on the server machine before another update can start.")
                    : String(localized: "This update can't be installed right now. Resolve the blocking checks below and try again."))
            return UpgradeRiskBanner(
                kind: .hardBlock,
                title: title,
                message: message,
                autoPausedMessage: nil,
                notes: releaseNotes(for: status),
                checks: checks
            )
        }
        guard status.hasClientCompatWarning else { return nil }
        let newly = status.upgrade?.newlyIncompatibleCount ?? 0
        let previous = status.upgrade?.previouslyIncompatibleCount ?? 0
        let message = clientCompatSummary(newlyIncompatible: newly, previouslyIncompatible: previous)
        let autoPaused: String? = status.auto
            ? String(localized: "Automatic update is paused until affected apps are updated or you confirm manually.")
            : nil
        return UpgradeRiskBanner(
            kind: .clientCompatWarning,
            title: String(localized: "Some Devices Need an App Update"),
            message: message,
            autoPausedMessage: autoPaused,
            selfLockWarning: initiatingClientLockoutWarning(for: status),
            checks: []
        )
    }

    static func clientCompatSummary(newlyIncompatible: Int, previouslyIncompatible: Int) -> String {
        if newlyIncompatible > 0 {
            let primary = newlyIncompatible == 1
                ? String(localized: "Updating the Persona server will disconnect 1 device until its Persona app is updated.")
                : String(localized: "Updating the Persona server will disconnect \(newlyIncompatible) devices until their Persona apps are updated.")
            if previouslyIncompatible > 0 {
                let extra = previouslyIncompatible == 1
                    ? String(localized: "1 other device is already incompatible.")
                    : String(localized: "\(previouslyIncompatible) other devices are already incompatible.")
                return "\(primary) \(extra)"
            }
            return primary
        }
        if previouslyIncompatible > 0 {
            return previouslyIncompatible == 1
                ? String(localized: "1 device is already incompatible with this Persona server and should be updated.")
                : String(localized: "\(previouslyIncompatible) devices are already incompatible with this Persona server and should be updated.")
        }
        return String(localized: "Some connected or recently seen Persona apps need an update before upgrading the Persona server.")
    }

    static func platformTitle(_ platform: String?) -> String? {
        guard let raw = trimmedNonEmpty(platform)?.lowercased() else { return nil }
        let normalized = raw.hasSuffix("-app") ? String(raw.dropLast(4)) : raw
        switch normalized {
        case "ios": return "iOS"
        case "ipados": return "iPadOS"
        case "macos": return "macOS"
        case "watchos": return "watchOS"
        case "visionos": return "visionOS"
        case "android": return "Android"
        case "harmony": return "HarmonyOS"
        default: return raw
        }
    }

    static func platformSymbol(_ platform: String?) -> String {
        let raw = trimmedNonEmpty(platform)?.lowercased() ?? ""
        let normalized = raw.hasSuffix("-app") ? String(raw.dropLast(4)) : raw
        switch normalized {
        case "ios", "ipados", "android", "harmony": return Theme.Icon.phone
        case "macos": return Theme.Icon.laptop
        case "watchos": return Theme.Icon.watch
        case "visionos": return Theme.Icon.glasses
        default: return Theme.Icon.machines
        }
    }

    static func clientVersionText(version: String?, build: String?) -> String? {
        let v = trimmedNonEmpty(version)
        let b = trimmedNonEmpty(build)
        switch (v, b) {
        case let (v?, b?) where !v.contains("+\(b)") && !v.contains("(\(b))"):
            return "\(v) (\(b))"
        case let (v?, _):
            return v
        case let (nil, b?):
            return String(localized: "Build \(b)")
        case (nil, nil):
            return nil
        }
    }

    static func checkTitle(_ code: String) -> String {
        switch code {
        case "database_incompatible": String(localized: "Database compatibility check failed")
        case "extension_incompatible": String(localized: "Installed extension isn't compatible")
        case "client_incompatible": String(localized: "Older Persona apps won't be able to connect")
        case "api_mcp_change": String(localized: "API or MCP tool change detected")
        case "configuration_incompatible": String(localized: "Server configuration needs adjustment")
        case "topology_unsupported": String(localized: "Server deployment topology isn't supported")
        case "backup_unavailable": String(localized: "Pre-update backup isn't available")
        case "check_required": String(localized: "Manual upgrade check required")
        default: String(localized: "Upgrade compatibility check")
        }
    }

    static func nextStepTitle(_ step: String?) -> String? {
        guard let step = trimmedNonEmpty(step) else { return nil }
        switch step {
        case "check_backup": return String(localized: "Check your server backup before retrying.")
        case "update_extension": return String(localized: "Update or disable incompatible extensions first.")
        case "update_client": return String(localized: "Update Persona apps on the affected devices first.")
        case "review_api_mcp": return String(localized: "Review the API and MCP tool changes.")
        case "review_configuration": return String(localized: "Review the Persona server configuration.")
        case "inspect_local_recovery": return String(localized: "Check the recovery instructions on the server machine.")
        case "review_update": return String(localized: "Review the update details before proceeding.")
        default: return String(localized: "Review the server update status before retrying.")
        }
    }

    private static func makeCheckRows(_ checks: [HubUpdateStatus.UpgradeCheck], blockingOnly: Bool) -> [UpgradeCheckRow] {
        var seen: [String: Int] = [:]
        return checks.compactMap { check in
            let blocking = check.severity == "blocking"
            if blockingOnly && !blocking { return nil }
            let base = "\(check.category)|\(check.code)|\(check.severity)|\(check.nextStep)"
            let count = seen[base, default: 0]
            seen[base] = count + 1
            return UpgradeCheckRow(
                id: count == 0 ? base : "\(base)#\(count)",
                title: checkTitle(check.code),
                nextStep: nextStepTitle(check.nextStep),
                blocking: blocking
            )
        }
    }

    static func developmentUnavailableReason(_ status: HubUpdateStatus) -> String? {
        guard showsSourcePicker(status), let dev = status.development, !dev.configured else { return nil }
        if let why = trimmedNonEmpty(dev.why) { return why }
        return String(localized: "Web development updates need a Linux or macOS hub that starts the built-in assistant.")
    }

    static func autoSectionFooter(_ status: HubUpdateStatus) -> String {
        guard showsSourcePicker(status) else {
            return String(localized: "When on, new versions install themselves once the assistant and all agents are idle, and you get a notification afterward.")
        }
        switch status.updateSource {
        case .release:
            return String(localized: "Tracks stable releases. When auto-update is on, new versions install once the assistant and all agents are idle. An update in progress must finish before switching sources.")
        case .beta:
            return String(localized: "Tracks prereleases from the beta channel. Choose Release to return to stable updates. An update in progress must finish before switching sources.")
        case .webDev:
            return String(localized: "Tracks Web development builds from the configured branch. Auto-update checks hourly, backs up before installing, and turns off if you switch sources. An update in progress must finish before switching sources.")
        }
    }

    static func shortCommit(_ commit: String?) -> String? {
        guard let trimmed = trimmedNonEmpty(commit) else { return nil }
        return String(trimmed.prefix(12))
    }

    static func versionMetadata(for status: HubUpdateStatus, now: Date = AppClock.now) -> VersionMetadata? {
        let isWebDevBuild = status.runningChannel == "web-dev"
        let commit = shortCommit(status.development?.currentCommit)
        guard isWebDevBuild || commit != nil else { return nil }
        let branch = trimmedNonEmpty(status.development?.branch)
        let updated = WhenText.text(of: status.development?.currentUpdatedAt, now: now)
        let updatedText = updated.isEmpty ? nil : updated
        if branch == nil && commit == nil && updatedText == nil { return nil }
        return VersionMetadata(branch: branch, commit: commit, updatedText: updatedText)
    }

    static func latestSubtitle(for latest: HubUpdateStatus.Latest, now: Date = AppClock.now) -> String? {
        var parts: [String] = []
        if let branch = trimmedNonEmpty(latest.branch) { parts.append(branch) }
        if let commit = shortCommit(latest.commit) { parts.append(commit) }
        let updated = WhenText.text(of: latest.updatedAt, now: now)
        if !updated.isEmpty { parts.append(updated) }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    static func workingTitle(for status: HubUpdateStatus, cancelling: Bool) -> String {
        let isCancelling = cancelling || status.cancelling
        guard isCancelling else { return status.stateTitle }
        if status.state == "backing_up", !isEarlyPreflight(status.developmentProgress) {
            return String(localized: "Will stop after backup finishes…")
        }
        return String(localized: "Cancelling…")
    }

    static func progressSummary(for status: HubUpdateStatus, cancelling: Bool = false) -> ProgressSummary? {
        guard let progress = status.developmentProgress, progress.phase == status.state else { return nil }
        let stepCounter = progress.stepIndex > 0 && progress.stepTotal > 0 ? "\(progress.stepIndex)/\(progress.stepTotal)" : nil
        let clampedPercent = progress.percent.map { min(100, max(0, $0)) }
        let fraction = clampedPercent.map { Double($0) / 100.0 }
        let percentText = clampedPercent.map { "\($0)%" }

        var details: [String] = []
        if let itemLabel = trimmedNonEmpty(progress.itemLabel) {
            details.append(itemLabel)
        }
        if let bytesDone = progress.bytesDone {
            let doneText = MetricFormat.bytes(max(0, bytesDone))
            if let bytesTotal = progress.bytesTotal, bytesTotal > 0 {
                details.append("\(doneText) / \(MetricFormat.bytes(bytesTotal))")
            } else {
                details.append(doneText)
            }
        }
        if let bytesPerSecond = progress.bytesPerSecond, bytesPerSecond > 0 {
            details.append(MetricFormat.rate(Double(bytesPerSecond)))
        }
        if let done = progress.itemDone, let total = progress.itemTotal, total > 0 {
            details.append(itemCountText(step: progress.step, done: done, total: total))
        }

        let elapsedText: String? = progress.elapsedSeconds >= 0
            ? String(localized: "Elapsed \(formatDuration(seconds: progress.elapsedSeconds))")
            : nil

        return ProgressSummary(
            phaseTitle: workingTitle(for: status, cancelling: cancelling),
            stepTitle: stepTitle(progress.step),
            stepCounter: stepCounter,
            fraction: fraction,
            percentText: percentText,
            detailLine: details.isEmpty ? nil : details.joined(separator: " · "),
            elapsedText: elapsedText
        )
    }

    static func cancelAction(for status: HubUpdateStatus, cancelling: Bool) -> CancelAction? {
        guard status.canCancel else { return nil }
        let isCancelling = cancelling || status.cancelling
        return CancelAction(
            title: isCancelling ? String(localized: "Cancelling…") : String(localized: "Cancel Update"),
            isDisabled: isCancelling
        )
    }

    static func historySourceBadge(for record: HubUpdateRecord) -> String? {
        guard let raw = trimmedNonEmpty(record.source) else { return nil }
        if let source = HubUpdateSource(rawValue: raw) {
            return source == .release ? nil : sourceTitle(source)
        }
        return raw
    }

    static func historyCommit(for record: HubUpdateRecord) -> String? {
        guard let short = shortCommit(record.commit) else { return nil }
        if record.toVersion.localizedCaseInsensitiveContains(short) { return nil }
        return short
    }

    static func stepTitle(_ step: String) -> String {
        switch step {
        case "preflight": String(localized: "Check backup settings")
        case "fetch": String(localized: "Fetch commit")
        case "npm_install": String(localized: "Install Web dependencies")
        case "web_build": String(localized: "Build Web app and public sharing")
        case "runtime_packages": String(localized: "Package runtime assets")
        case "go_build": String(localized: "Compile programs")
        case "manifest": String(localized: "Verify package checksums")
        case "quiesce": String(localized: "Pause writers")
        case "database_dump": String(localized: "Dump databases")
        case "archive_files": String(localized: "Archive history files")
        case "archive_programs": String(localized: "Archive programs and computer packages")
        case "resume_writers": String(localized: "Resume writers")
        case "verify_snapshot": String(localized: "Verify snapshot")
        case "prepare_artifacts": String(localized: "Stage programs and computer packages")
        default:
            trimmedNonEmpty(step.replacingOccurrences(of: "_", with: " ")) ?? String(localized: "Current step")
        }
    }

    static func formatDuration(seconds: Int) -> String {
        let s = max(0, seconds)
        if s < 60 { return String(localized: "\(s) s") }
        if s < 3600 {
            return s % 60 == 0
                ? String(localized: "\(s / 60) min [Chat View a38788]")
                : String(localized: "\(s / 60)m \(s % 60)s")
        }
        return String(localized: "\(s / 3600) hr \(s % 3600 / 60) min")
    }

    private static func itemCountText(step: String, done: Int, total: Int) -> String {
        switch step {
        case "archive_files": String(localized: "Files \(done)/\(total)")
        case "database_dump": String(localized: "Databases \(done)/\(total)")
        default: String(localized: "Items \(done)/\(total)")
        }
    }

    private static func isEarlyPreflight(_ progress: HubUpdateStatus.DevelopmentProgress?) -> Bool {
        progress?.phase == "backing_up" && progress?.step == "preflight" && progress?.stepTotal == 1
    }

    private static func trimmedNonEmpty(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }
}

/// The page.
struct HubSettingsPage: View {
    @Environment(AppModel.self) private var app
    @State private var model: HubUpdateModel
    @State private var confirmNow = false
    @State private var showCollapsedClients = false

    init(model: HubUpdateModel = HubUpdateModel()) { _model = State(initialValue: model) }

    var body: some View {
        SettingsForm {
            if app.hubCompat != .ok {
                compatBannerSection(app.hubCompat)
            }
            if model.unsupported {
                Section {
                    Text("This hub is too old to check or update its version from the app. Update it once with install.sh on the hub machine and it will work.")
                        .foregroundStyle(.secondary)
                }
            } else if let s = model.status {
                versionSection(s)
                updateSection(s)
                if s.canUpdate || HubUpdatePresentation.showsSourcePicker(s) { autoSection(s) }
                if let hide = s.hideUpdateNotice { noticeSection(hide) }
                nodesSection
                if !model.history.isEmpty { historySection }
            } else if let e = model.error {
                Section { Text(e).foregroundStyle(.secondary) }
            } else {
                Section { ProgressView().frame(maxWidth: .infinity) }
            }
        }
        .accessibilityIdentifier("hub.page") // UI tests find the page by this, not by its title (#22907)
        .themedPage()
        .detailTitle("hub")
        .task {
            await model.load()
            #if DEBUG
            if UserDefaults.standard.bool(forKey: "triggerHubUpdate") { await model.update(now: false) }
            #endif
        }
        // Before the version was read, pulling down reads it again (a check needs a hub that answered).
        .refreshable { if model.status == nil { await model.load() } else { await model.check() } }
        .onDisappear { model.supersedeCheck() }
        .onChange(of: app.hubUpdate) { _, s in
            if let s, s != model.status { model.apply(s, fromEvent: true) }
        }
        .accessibleConfirmationDialog("Update Now?", isPresented: $confirmNow, titleVisibility: .visible) {
            Button("Update Now", role: .destructive) { Task { await model.update(now: true) } }
        } message: {
            Text("This won't wait for them to finish: anything waiting on the hub is interrupted (the assistant's current turn, uploads in progress, terminal connections). Agents in herdr aren't affected and reconnect once the hub is back.")
        }
        .sheet(item: Binding(get: { model.pendingClientCompat }, set: { if $0 == nil { model.dismissClientCompatConfirmation() } })) { confirmation in
            HubClientCompatConfirmSheet(
                confirmation: confirmation,
                confirming: model.confirmingClientCompat,
                onUpdateAppsFirst: { model.dismissClientCompatConfirmation() },
                onUpgradeAnyway: { Task { await model.confirmClientCompatUpgrade() } }
            )
        }
    }

    // MARK: Sections

    private func compatBannerSection(_ compat: HubCompat) -> some View {
        let title = compat == .appTooOld
            ? String(localized: "App Update Required")
            : String(localized: "Hub Update Required")
        let detail = app.live.incompatibleMessage ?? compat.defaultFailureMessage
        return Section {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.errorFilled)
                    .foregroundStyle(Theme.caution)
                    .padding(.top, Theme.Space.xxs)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title)
                        .font(Theme.Font.bodyStrong)
                    Text(detail)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .padding(.vertical, Theme.Space.xxs)
            .accessibilityIdentifier("hub.compat.disconnected")
        }
    }

    private func versionSection(_ s: HubUpdateStatus) -> some View {
        let meta = HubUpdatePresentation.versionMetadata(for: s)
        return Section {
            Group {
                info(String(localized: "Version"), s.version, code: true)
                info(String(localized: "Channels"), s.channelTitle)
                if let branch = meta?.branch { info(String(localized: "Branch"), branch) }
                if let commit = meta?.commit { info(String(localized: "Commit"), commit, code: true) }
                if let updated = meta?.updatedText { info(String(localized: "Build Updated"), updated) }
                if let at = s.lastCheck { info(String(localized: "Last Checked"), WhenText.text(of: at)) }
                Button {
                    Task { await model.check() }
                } label: {
                    HStack {
                        Text(model.checking ? String(localized: "Checking…") : String(localized: "Check for Updates")).lineLimit(1)
                        if model.checking { Spacer(); ProgressView().controlSize(.small) }
                    }
                }
                .disabled(HubUpdatePresentation.isCheckDisabled(s, checking: model.checking, savingSource: model.savingSource))
                .accessibilityIdentifier("hub.check")
            }
            .bareListRow()
        }
    }

    @ViewBuilder private func updateSection(_ s: HubUpdateStatus) -> some View {
        let banner = model.riskBanner
        Section {
            if s.channel == "docker" {
                dockerRows(s)
            } else if s.isHardBlocked, let banner {
                hardBlockRows(s, banner: banner)
            } else if !s.canUpdate {
                Text(s.whyNot.map { String(localized: "This hub doesn't update itself: \($0).") } ?? String(localized: "This hub doesn't update itself.")).foregroundStyle(.secondary)
            } else if let l = s.latest, l.newer {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text("New Version \(l.version) [Hub Update Views cf4c45]").font(Theme.Font.bodyStrong).lineLimit(1)
                    if let subtitle = HubUpdatePresentation.latestSubtitle(for: l) {
                        Text(subtitle)
                            .font(Theme.Font.code)
                            .foregroundStyle(.secondary)
                            .lineLimit(2)
                            .accessibilityIdentifier("hub.latestMeta")
                    }
                    if let notes = model.latestNotes {
                        Text(notes)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                            .textSelection(.enabled)
                            .accessibilityIdentifier("hub.latestNotes")
                    }
                    if l.bad {
                        Label("This version failed to start last time and was rolled back; auto-update won't install it again.", systemImage: Theme.Icon.error)
                            .font(Theme.Font.secondary).foregroundStyle(Theme.caution)
                    } else if let banner, banner.kind == .clientCompatWarning {
                        clientCompatWarningBlock(banner, partition: model.affectedClientsPartition)
                    } else if let why = l.held, s.auto {
                        Label("Auto-update won't install this version: \(why). If you're sure it's fine, update manually.", systemImage: Theme.Icon.error)
                            .font(Theme.Font.secondary).foregroundStyle(Theme.caution)
                            .accessibilityIdentifier("hub.held")
                    }
                }
                if s.working {
                    progressRows(s)
                } else {
                    Button {
                        Task { await model.update(now: false) }
                    } label: {
                        Text("Update Hub").lineLimit(1).frame(maxWidth: .infinity) // the version is right above
                    }
                    .themedButton(prominent: true)
                    .disabled(HubUpdatePresentation.isUpdateDisabled(s, savingSource: model.savingSource))
                    .listRowBackground(Color.clear)
                    .accessibilityIdentifier("hub.update")
                }
            } else if s.working {
                progressRows(s)
            } else {
                Label("Up to Date", systemImage: Theme.Icon.successFilled).foregroundStyle(Theme.positive)
            }
            if let e = s.error, !e.isEmpty, !s.working, !s.isHardBlocked {
                Text(e).font(Theme.Font.secondary).foregroundStyle(s.state == "rolled_back" ? Theme.caution : Theme.danger)
            }
        } header: {
            SettingsHeading(String(localized: "Update [Hub Update Views 3055a0]"))
        } footer: {
            if s.canUpdate && !s.isHardBlocked {
                Text("Updates wait until the assistant and all agents are idle before restarting the hub; if the new version doesn't start, it rolls back automatically. Connections drop briefly during the restart.")
            }
        }
    }

    @ViewBuilder private func hardBlockRows(_ s: HubUpdateStatus, banner: HubUpdatePresentation.UpgradeRiskBanner) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if let l = s.latest, l.newer {
                Text("New Version \(l.version) [Hub Update Views cf4c45]")
                    .font(Theme.Font.bodyStrong)
                    .lineLimit(1)
            }
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.critical)
                    .foregroundStyle(Theme.danger)
                    .padding(.top, Theme.Space.xxs)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(banner.title)
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(Theme.danger)
                    Text(banner.message)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            ForEach(banner.checks) { check in
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(check.title)
                        .font(Theme.Font.secondaryStrong)
                        .foregroundStyle(check.blocking ? Theme.danger : Theme.caution)
                    if let nextStep = check.nextStep {
                        Text(nextStep)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .padding(.top, Theme.Space.xxs)
            }
            if let notes = banner.notes {
                Text(notes)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
                    .padding(.top, Theme.Space.xxs)
                    .accessibilityIdentifier("hub.upgrade.hardBlockNotes")
            }
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityIdentifier("hub.upgrade.hardBlock")
    }

    @ViewBuilder private func clientCompatWarningBlock(_ banner: HubUpdatePresentation.UpgradeRiskBanner,
                                                       partition: HubUpdatePresentation.AffectedClientPartition) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if let selfLockWarning = banner.selfLockWarning {
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.critical)
                        .foregroundStyle(Theme.danger)
                        .padding(.top, Theme.Space.xxs)
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text("This Device Will Disconnect")
                            .font(Theme.Font.secondaryStrong)
                            .foregroundStyle(Theme.danger)
                        Text(selfLockWarning)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.primary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .accessibilityElement(children: .combine)
                .accessibilityIdentifier("hub.upgrade.selfLockWarning")
            }
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.error)
                    .foregroundStyle(Theme.caution)
                    .padding(.top, Theme.Space.xxs)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(banner.title)
                        .font(Theme.Font.secondaryStrong)
                        .foregroundStyle(Theme.caution)
                    Text(banner.message)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    if let autoPaused = banner.autoPausedMessage {
                        Text(autoPaused)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.caution)
                            .fixedSize(horizontal: false, vertical: true)
                            .accessibilityIdentifier("hub.upgrade.autoPaused")
                    }
                }
            }
            .accessibilityIdentifier("hub.upgrade.clientWarning")
            if !partition.isEmpty {
                HubAffectedClientsList(partition: partition, showCollapsed: $showCollapsedClients, compact: true)
            }
        }
        .padding(.top, Theme.Space.xxs)
    }

    @ViewBuilder private func progressRows(_ s: HubUpdateStatus) -> some View {
        if let progress = HubUpdatePresentation.progressSummary(for: s, cancelling: model.cancelling) {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.s) {
                    if progress.fraction == nil {
                        ProgressView().controlSize(.small)
                    }
                    Text(progress.phaseTitle)
                        .font(Theme.Font.bodyStrong)
                        .lineLimit(1)
                    Spacer(minLength: Theme.Space.s)
                    if let counter = progress.stepCounter {
                        Text(counter)
                            .font(Theme.Font.caption)
                            .monospacedDigit()
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                HStack(spacing: Theme.Space.s) {
                    Text(progress.stepTitle)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                    Spacer(minLength: Theme.Space.s)
                    if let percentText = progress.percentText {
                        Text(percentText)
                            .font(Theme.Font.captionStrong)
                            .monospacedDigit()
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                if let fraction = progress.fraction {
                    ProgressView(value: fraction)
                        .tint(Theme.accent)
                }
                if progress.detailLine != nil || progress.elapsedText != nil {
                    HStack(spacing: Theme.Space.s) {
                        if let detail = progress.detailLine {
                            Text(detail)
                                .font(Theme.Font.caption)
                                .monospacedDigit()
                                .foregroundStyle(.secondary)
                                .lineLimit(2)
                        }
                        Spacer(minLength: Theme.Space.s)
                        if let elapsed = progress.elapsedText {
                            Text(elapsed)
                                .font(Theme.Font.caption)
                                .monospacedDigit()
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                        }
                    }
                }
            }
            .padding(.vertical, Theme.Space.xxs)
            .accessibilityIdentifier("hub.progress")
        } else {
            HStack(spacing: Theme.Space.s) {
                ProgressView().controlSize(.small)
                Text(HubUpdatePresentation.workingTitle(for: s, cancelling: model.cancelling)).lineLimit(1)
                if let p = s.progress, s.state == "downloading" { Text(p).font(Theme.Font.code).foregroundStyle(.secondary).lineLimit(1) }
            }
            .accessibilityIdentifier("hub.progress")
        }
        if s.state == "waiting_idle", !s.busy.isEmpty {
            ForEach(s.busy) { b in
                Label {
                    Text(b.title).lineLimit(1)
                    Text(b.machine).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                } icon: {
                    ThemedIcon(Theme.Icon.inProgress).foregroundStyle(Theme.busy)
                }
            }
            Button(role: .destructive) { confirmNow = true } label: { Text("Update Now…").lineLimit(1) }
                .disabled(model.cancelling)
                .accessibilityIdentifier("hub.updateNow")
        }
        if let cancel = HubUpdatePresentation.cancelAction(for: s, cancelling: model.cancelling) {
            Button(role: .destructive) {
                Task { await model.cancel() }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    if cancel.isDisabled { ProgressView().controlSize(.small) }
                    Text(cancel.title).lineLimit(1)
                }
                .frame(maxWidth: .infinity)
            }
            .themedButton()
            .disabled(cancel.isDisabled)
            .listRowBackground(Color.clear)
            .accessibilityIdentifier("hub.cancel")
        }
    }

    @ViewBuilder private func dockerRows(_ s: HubUpdateStatus) -> some View {
        if let l = s.latest, l.newer {
            Text("New Image \(l.version)").font(Theme.Font.bodyStrong).lineLimit(1)
            if let im = s.image, im.pinned {
                // `pull` alone keeps the version the tag names: the tag changes first.
                Text("On the hub machine (NAS), change PERSONA_IMAGE in the .env next to the compose file to:").foregroundStyle(.secondary)
                copyRow(im.name + ":" + l.version)
                Text("Then run this in that directory:").foregroundStyle(.secondary)
            } else {
                Text("On the hub machine (NAS), run this in the compose file's directory:").foregroundStyle(.secondary)
            }
        } else {
            Text("A Docker hub updates with a new image: when one is out, run this in the compose file's directory").foregroundStyle(.secondary)
        }
        copyRow(Self.dockerCommand)
    }

    private func copyRow(_ text: String) -> some View {
        HStack {
            Text(text).font(Theme.Font.code).lineLimit(1).minimumScaleFactor(0.7).textSelection(.enabled)
            Spacer(minLength: Theme.Space.s)
            Button { UIPasteboard.general.string = text; Haptics.success() } label: {
                ThemedIcon(Theme.Icon.copy)
            }
            .buttonStyle(.borderless)
            .accessibilityLabel("Copy [Message Menu 63d90d]")
        }
    }

    static let dockerCommand = "docker compose pull && docker compose up -d"

    private func autoSection(_ s: HubUpdateStatus) -> some View {
        Section {
            if s.canUpdate {
                Toggle(isOn: Binding(get: { s.auto }, set: { on in Task { await model.setAuto(on) } })) {
                    Text("Update Hub Automatically").lineLimit(1)
                }
                .disabled(model.savingSource)
                .accessibilityIdentifier("hub.auto")
            }
            if HubUpdatePresentation.showsSourcePicker(s) {
                sourcePickerRow(s)
                if let reason = HubUpdatePresentation.developmentUnavailableReason(s) {
                    Text(reason)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("hub.source.why")
                }
            }
        } footer: {
            Text(HubUpdatePresentation.autoSectionFooter(s))
        }
    }

    private func noticeSection(_ hide: Bool) -> some View {
        Section {
            Toggle(isOn: Binding(get: { hide }, set: { on in Task { await model.setHideUpdateNotice(on) } })) {
                Text("Hide server update notices").lineLimit(1)
            }
            .disabled(model.savingHideNotice || model.savingSource)
            .accessibilityIdentifier("hub.hideUpdateNotice")
        } footer: {
            Text("Hides routine update and new-image banners across clients. Compatibility alerts, active updates, and rollback notices still appear.")
        }
    }

    private func sourcePickerRow(_ s: HubUpdateStatus) -> some View {
        let options = HubUpdatePresentation.sourceOptions(for: s)
        let disabled = HubUpdatePresentation.isSourceSwitchDisabled(s, savingSource: model.savingSource)
        return LabeledContent {
            HStack(spacing: Theme.Space.xs) {
                if model.savingSource {
                    ProgressView().controlSize(.small)
                }
                Menu {
                    ForEach(options) { option in
                        Button {
                            guard option.source != s.updateSource else { return }
                            Task { await model.setSource(option.source) }
                        } label: {
                            if option.isSelected {
                                Label(option.title, systemImage: Theme.Icon.done)
                            } else {
                                Text(option.title)
                            }
                        }
                        .disabled(!option.isEnabled)
                        .accessibilityIdentifier("hub.source.\(option.source.rawValue)")
                    }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        Text(HubUpdatePresentation.sourceTitle(s.updateSource))
                            .lineLimit(1)
                        ThemedIcon(Theme.Icon.choices)
                            .font(Theme.Font.caption)
                    }
                    .foregroundStyle(disabled ? .secondary : .primary)
                }
                .disabled(disabled)
                .accessibilityIdentifier("hub.source")
            }
        } label: {
            Text("Update Source").lineLimit(1)
        }
    }

    private var nodesSection: some View {
        Section {
            ForEach(app.machines) { m in
                NavigationLink(value: MachineDetailRoute(id: m.id)) {
                    HStack(spacing: Theme.Space.s) {
                        Text(m.name).lineLimit(1)
                        Spacer(minLength: Theme.Space.s)
                        if m.nodeMismatch == true { Chip(text: String(localized: "Mismatch"), look: .tone(StatusPalette.working)) }
                        Text(m.nodeVersion ?? (m.online ? String(localized: "Unknown [Session Modes 4d8c1c]") : String(localized: "Offline [Machine Entity be1b4f]")))
                            .font(Theme.Font.code).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
                    }
                }
            }
        } header: {
            SettingsHeading(String(localized: "personad on Your Computers"))
        } footer: {
            Text("After the hub updates, your computers keep their personad version unless auto_update_nodes is on in hub.json. To update one, tap it and choose Redeploy.")
        }
    }

    private var historySection: some View {
        Section {
            ForEach(model.history.prefix(10)) { r in
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.s) {
                        Text(r.resultTitle).font(Theme.Font.bodyStrong)
                            .foregroundStyle(historyResultColor(r.result))
                            .lineLimit(1)
                        if r.auto { Chip(text: String(localized: "Auto"), look: .outline) }
                        if let sourceBadge = HubUpdatePresentation.historySourceBadge(for: r) {
                            Chip(text: sourceBadge, look: .neutral, shrinks: true)
                        }
                        Spacer(minLength: Theme.Space.s)
                        if let at = r.ended ?? r.started { Text(WhenText.text(of: at)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1) }
                    }
                    Text("\(r.fromVersion) → \(r.toVersion)").font(Theme.Font.code).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
                    if let commit = HubUpdatePresentation.historyCommit(for: r) {
                        Text(commit).font(Theme.Font.code).foregroundStyle(.secondary).lineLimit(1)
                    }
                    if let why = r.reason, !why.isEmpty { Text(why).font(Theme.Font.caption).foregroundStyle(.secondary) }
                }
            }
        } header: {
            SettingsHeading(String(localized: "Update History"))
        }
    }

    private func historyResultColor(_ result: String) -> Color {
        switch result {
        case "updated": Theme.positive
        case "rolled_back", "held": Theme.caution
        case "cancelled": .secondary
        default: Theme.danger
        }
    }

    @ViewBuilder private func info(_ title: String, _ value: String, code: Bool = false) -> some View {
        SettingsInfoRow(title, value, code: code)
    }
}

/// Reusable affected-devices list (online first, recently offline next, long-offline collapsed by default).
private struct HubAffectedClientsList: View {
    let partition: HubUpdatePresentation.AffectedClientPartition
    @Binding var showCollapsed: Bool
    var compact = false

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            ForEach(partition.visible) { row in
                clientRow(row)
            }
            if !partition.collapsed.isEmpty {
                Button {
                    withAnimation(Theme.Motion.standard) { showCollapsed.toggle() }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(showCollapsed ? Theme.Icon.collapse : Theme.Icon.expand)
                            .font(Theme.Font.caption)
                        Text(showCollapsed
                             ? String(localized: "Hide \(partition.collapsed.count) inactive devices")
                             : String(localized: "Show \(partition.collapsed.count) inactive devices"))
                            .font(Theme.Font.captionStrong)
                            .lineLimit(1)
                        Spacer(minLength: 0)
                    }
                    .foregroundStyle(.secondary)
                    .padding(.vertical, Theme.Space.xxs)
                }
                .buttonStyle(.borderless)
                .accessibilityIdentifier("hub.compatConfirm.collapsedToggle")
                if showCollapsed {
                    ForEach(partition.collapsed) { row in
                        clientRow(row)
                    }
                }
            }
        }
    }

    private func clientRow(_ row: HubUpdatePresentation.AffectedClientRow) -> some View {
        HStack(alignment: .center, spacing: Theme.Space.s) {
            ThemedIcon(row.symbol)
                .foregroundStyle(row.online ? Theme.accent : .secondary)
                .scaledFrame(width: Theme.Size.iconS)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(spacing: Theme.Space.xs) {
                    Text(row.title)
                        .font(compact ? Theme.Font.secondaryStrong : Theme.Font.bodyStrong)
                        .lineLimit(1)
                    if row.online {
                        Chip(text: String(localized: "Online"), look: .tone(StatusPalette.unread))
                    }
                    if row.previouslyIncompatible {
                        Chip(text: String(localized: "Already incompatible"), look: .neutral, shrinks: true)
                    }
                }
                HStack(spacing: Theme.Space.xs) {
                    if let detail = row.detail {
                        Text(detail)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                    if !row.online {
                        Text(row.statusText)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
            }
            Spacer(minLength: 0)
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("hub.compatConfirm.client")
    }
}

/// Native confirmation sheet shown when manual `POST /api/v1/hub/update` returns HTTP 409 `client_compat_warning`.
/// Recommends updating apps first while allowing explicit confirmation carrying `confirm_client_compat`.
private struct HubClientCompatConfirmSheet: View {
    let confirmation: HubUpdateModel.ClientCompatConfirmation
    let confirming: Bool
    let onUpdateAppsFirst: () -> Void
    let onUpgradeAnyway: () -> Void
    @State private var showCollapsed = false

    var body: some View {
        let partition = confirmation.partition
        NavigationStack {
            SettingsForm {
                if let selfLockWarning = confirmation.selfLockWarning {
                    Section {
                        HStack(alignment: .top, spacing: Theme.Space.s) {
                            ThemedIcon(Theme.Icon.critical)
                                .foregroundStyle(Theme.danger)
                                .padding(.top, Theme.Space.xxs)
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text("This Device Will Disconnect")
                                    .font(Theme.Font.bodyStrong)
                                    .foregroundStyle(Theme.danger)
                                Text(selfLockWarning)
                                    .font(Theme.Font.secondary)
                                    .foregroundStyle(.primary)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                        .padding(.vertical, Theme.Space.xxs)
                        .accessibilityElement(children: .combine)
                        .accessibilityIdentifier("hub.compatConfirm.selfLockWarning")
                    }
                }

                Section {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.errorFilled)
                            .foregroundStyle(Theme.caution)
                            .padding(.top, Theme.Space.xxs)
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            Text("Update Apps Before Upgrading Hub?")
                                .font(Theme.Font.heading)
                            Text(confirmation.summary)
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                            if let version = confirmation.status.latest?.version, !version.isEmpty {
                                Text("Target version: \(version)")
                                    .font(Theme.Font.code)
                                    .foregroundStyle(.secondary)
                                    .lineLimit(1)
                            }
                        }
                    }
                    .padding(.vertical, Theme.Space.xxs)
                }

                if !partition.isEmpty {
                    Section {
                        HubAffectedClientsList(partition: partition, showCollapsed: $showCollapsed)
                    } header: {
                        SettingsHeading(String(localized: "Affected Devices"))
                    }
                }

                Section {
                    Button {
                        onUpdateAppsFirst()
                    } label: {
                        Text("Update Apps First")
                            .lineLimit(1)
                            .minimumScaleFactor(0.85)
                            .frame(maxWidth: .infinity)
                    }
                    .themedButton(prominent: true)
                    .disabled(confirming)
                    .listRowBackground(Color.clear)
                    .accessibilityIdentifier("hub.compatConfirm.updateAppsFirst")

                    Button(role: .destructive) {
                        onUpgradeAnyway()
                    } label: {
                        HStack(spacing: Theme.Space.xs) {
                            if confirming { ProgressView().controlSize(.small) }
                            Text("Update Hub Anyway")
                                .lineLimit(1)
                                .minimumScaleFactor(0.85)
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    .disabled(confirming)
                    .listRowBackground(Color.clear)
                    .accessibilityIdentifier("hub.compatConfirm.upgradeAnyway")
                }
            }
            .accessibilityIdentifier("hub.compatConfirm.sheet")
            .themedPage()
            .navigationTitle("Compatibility Check")
            .navigationBarTitleDisplayMode(.inline)
            .pageToolbar {
                SheetClose { onUpdateAppsFirst() }
            }
        }
        .presentationDetents([.large])
        .presentationDragIndicator(.visible)
    }
}

/// The one quiet line about the hub over the Agents list, like 「Mac 上的 Persona 已登录」 (docs/operations/hub-update.md「In the App」):
/// Auto-update is on (once), a newer version when auto-update is off, an update under way, one that went back, or that the
/// hub or the app is too old. No dialog; a tap opens the hub page.
struct HubNoticeRow: View {
    enum ActionKind: Equatable {
        case none
        case autoOn
        case review
        case update
    }

    @Environment(AppModel.self) private var model
    @State private var page = false

    var body: some View {
        if let notice = model.hubNotice {
            HStack(spacing: Theme.Space.s) {
                Group {
                    if case .updating = notice { ProgressView().controlSize(.mini) } else { ThemedIcon(Self.symbol(notice)) }
                }
                .foregroundStyle(Self.tint(notice))
                .scaledFrame(width: Theme.Size.iconS)
                Text(Self.text(notice)).foregroundStyle(.secondary).lineLimit(2)
                Spacer(minLength: Theme.Space.s)
                actions(notice).buttonStyle(.borderless) // in a list row: each button takes only its own taps
            }
            .font(Theme.Font.secondary)
            .contentShape(.rect)
            .onTapGesture { page = true }
            .accessibilityElement(children: .contain) // or the row's id hides its buttons' (docs/lessons/ios.md)
            .accessibilityIdentifier("agents.hubNotice")
            .sheet(isPresented: $page) { NavigationStack { HubSettingsPage().pageToolbar { closeButton } } }
        }
    }

    private var closeButton: some ToolbarContent {
        SheetClose { page = false }
    }

    static func text(_ n: HubNotice) -> String {
        switch n {
        case .appTooOld: String(localized: "This app is too old for this hub. Update it in TestFlight")
        case .hubTooOld: String(localized: "The hub is out of date; some features won't work")
        case .updating(let what): String(localized: "Hub updating: \(what)")
        case .rolledBack(let why, _): why
        case .autoOn: String(localized: "The hub updates itself when idle")
        case .upgradeBlocked(let v, _):
            v.isEmpty
                ? String(localized: "Persona server update blocked")
                : String(localized: "Persona server update blocked: \(v)")
        case .clientCompatPaused(let v, _, let count):
            if count == 1 {
                String(localized: "Auto-update to \(v) paused: 1 older app needs an update")
            } else if count > 1 {
                String(localized: "Auto-update to \(v) paused: \(count) older apps need an update")
            } else {
                String(localized: "Auto-update to \(v) paused: older apps need an update first")
            }
        case .clientCompatWarning(let v, _, let count):
            if count == 1 {
                String(localized: "Update 1 older app before upgrading to \(v)")
            } else if count > 1 {
                String(localized: "Update \(count) older apps before upgrading to \(v)")
            } else {
                String(localized: "Update older apps before upgrading to \(v)")
            }
        case .available(let v, _): String(localized: "Hub update available: \(v)")
        case .newImage(let v): String(localized: "New hub image: \(v)")
        }
    }

    static func isWarning(_ n: HubNotice) -> Bool {
        switch n {
        case .appTooOld, .hubTooOld, .rolledBack, .upgradeBlocked, .clientCompatPaused, .clientCompatWarning:
            true
        case .updating, .autoOn, .available, .newImage:
            false
        }
    }

    static func symbol(_ n: HubNotice) -> String {
        isWarning(n) ? Theme.Icon.error : Theme.Icon.hubUpdate
    }

    static func tint(_ n: HubNotice) -> Color {
        isWarning(n) ? Theme.caution : Theme.accent
    }

    static func actionKind(_ n: HubNotice) -> ActionKind {
        switch n {
        case .autoOn: .autoOn
        case .upgradeBlocked, .clientCompatPaused, .clientCompatWarning: .review
        case .available: .update
        case .rolledBack, .hubTooOld, .newImage, .appTooOld, .updating: .none
        }
    }

    @ViewBuilder private func actions(_ n: HubNotice) -> some View {
        switch Self.actionKind(n) {
        case .autoOn:
            Button(String(localized: "action.turnOff", defaultValue: "Turn Off")) { Task { await HubUpdateModel().setAuto(false) } }.lineLimit(1).accessibilityIdentifier("hubNotice.autoOff")
            Button("OK [Recordings Section de32e2]") { Task { await HubUpdateModel().noticeSeen() } }.lineLimit(1).accessibilityIdentifier("hubNotice.seen")
        case .review, .update:
            let isReview = Self.actionKind(n) == .review
            let title = isReview
                ? String(localized: "Review [Hub Update Views]")
                : String(localized: "Update [Hub Update Views 3055a0]")
            Button(title) {
                if isReview || model.hubUpdate?.hasClientCompatWarning == true || model.hubUpdate?.isHardBlocked == true {
                    page = true
                } else {
                    Task {
                        let started = await HubUpdateModel().update(now: false)
                        if !started { page = true }
                    }
                }
            }
            .lineLimit(1)
            .minimumScaleFactor(0.85)
            .accessibilityIdentifier(isReview ? "hubNotice.review" : "hubNotice.update")
            dismiss(n)
        case .none:
            dismiss(n)
        }
    }

    @ViewBuilder private func dismiss(_ n: HubNotice) -> some View {
        if let key = n.dismissKey {
            Button { model.dismissHubNotice(key) } label: { ThemedIcon(Theme.Icon.close) }
                .accessibilityLabel("Don't Show Again")
                .accessibilityIdentifier("hubNotice.dismiss")
        }
    }
}

/// Settings › Assistant › Skills: the current assistant's skills on its machine (GET /api/v1/skills), read only for now.
/// The route isn't one of the assistant's own (`APIClient.assistantRoute`), so the page names the assistant it opened for
/// (`currentAssistantSettings`): none for the default's.
@Observable final class SkillsModel {
    private(set) var skills: [AgentSkill] = []
    private(set) var machine: String?
    private(set) var loaded = false
    private(set) var error: String?
    @ObservationIgnored private let api: () -> APIClient?
    /// The client of the assistant the page opened for, kept from its first read.
    @ObservationIgnored private var scoped: APIClient?

    init(api: @escaping () -> APIClient? = { AppModel.shared.api }) { self.api = api }

    static var noHub: String { String(localized: "Not connected to the hub yet") }
    static var unreachable: String { String(localized: "Can't reach the hub") }
    static var machineSlow: String { String(localized: "The computer that runs the assistant didn't respond in time") }

    /// What the page says for a failed load: the hub's own reason when it gave one (409: no machine set for the
    /// assistant, 502: that machine offline), else why nothing came back. A bare 「读不到」 said none of it (#4274).
    /// Nil for a cancelled load (the page went away).
    static func failure(_ error: Error) -> String? {
        if error.isCancellation { return nil }
        // The hub answered, but the assistant's machine did not in time (its skills.list ran past the deadline).
        if let e = error as? APIError, e.status == 502, APIError.isTimeoutText(e.message) { return machineSlow }
        return error.shown ?? unreachable
    }

    func load() async {
        if scoped == nil { scoped = api()?.currentAssistantSettings() }
        guard let api = scoped else {
            error = Self.noHub
            loaded = true
            return
        }
        do {
            let r = try await api.skills()
            (skills, machine, error) = (r.skills, r.machine, nil)
        } catch {
            guard let shown = Self.failure(error) else { return }
            self.error = shown
        }
        loaded = true
    }
}

struct SkillsPage: View {
    @State private var model: SkillsModel

    init(model: SkillsModel = SkillsModel()) { _model = State(initialValue: model) }

    var body: some View {
        SettingsForm {
            if model.loaded && model.skills.isEmpty {
                Section {
                    EmptyStateView(symbol: Theme.Icon.skills, title: model.error == nil ? String(localized: "No Skills Yet") : String(localized: "Couldn't Load Skills"),
                                   message: model.error ?? String(localized: "Put skills in ~/.persona/skills/ on the computer that runs the assistant, one directory each (with a SKILL.md inside)."))
                }
            } else {
                Section {
                    ForEach(model.skills) { s in
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            HStack(spacing: Theme.Space.s) {
                                Text(s.name).font(Theme.Font.bodyStrong).lineLimit(1)
                                Spacer(minLength: Theme.Space.s)
                                Chip(text: s.source == "builtin" ? String(localized: "Built-in") : String(localized: "Mine"), look: s.source == "builtin" ? .outline : .neutral)
                            }
                            if let d = s.description, !d.isEmpty {
                                Text(d).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(3)
                            }
                        }
                    }
                } footer: {
                    Text(model.machine.map { String(localized: "Stored in ~/.persona/skills/ on \($0), one directory each (with a SKILL.md inside). Updating personad leaves them alone; changes take effect from the next new chat.") }
                         ?? String(localized: "Stored in ~/.persona/skills/ on the computer that runs the assistant, one directory each (with a SKILL.md inside). Updating personad leaves them alone; changes take effect from the next new chat."))
                }
            }
        }
        .themedPage()
        .detailTitle("Skills")
        .task { await model.load() }
        .refreshable { await model.load() }
    }
}
