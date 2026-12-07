import Foundation
import SwiftUI

/// Localized presentation helpers and formatting utilities for Web Publishing UI.
enum WebPublishingText {
    nonisolated static func formattedBytes(_ bytes: Int64) -> String {
        guard bytes > 0 else { return "0 B" }
        return ByteCountFormatter.string(fromByteCount: bytes, countStyle: .file)
    }

    static func filesAndSize(count: Int, bytes: Int64) -> String {
        let size = formattedBytes(bytes)
        if count == 1 {
            return String(localized: "1 file · \(size) [Web Publishing]")
        }
        return String(localized: "\(count) files · \(size) [Web Publishing]")
    }

    static func viewsCount(_ count: Int64) -> String {
        if count == 1 {
            return String(localized: "1 view [Web Publishing]")
        }
        return String(localized: "\(count) views [Web Publishing]")
    }

    static func lifetimeLabel(_ lifetime: WebPublishing.Lifetime) -> String {
        switch lifetime {
        case .oneDay: return String(localized: "1 day [Web Publishing]")
        case .sevenDays: return String(localized: "7 days [Web Publishing]")
        case .thirtyDays: return String(localized: "30 days [Web Publishing]")
        case .longTerm: return String(localized: "Long-term [Web Publishing]")
        case .unknown: return String(localized: "7 days [Web Publishing]")
        }
    }

    static func networkLabel(_ level: WebPublishing.NetworkLevel) -> String {
        switch level {
        case .offline: return String(localized: "Offline [Web Publishing]")
        case .open: return String(localized: "Open network [Web Publishing]")
        case .standard, .unknown: return String(localized: "Standard [Web Publishing]")
        }
    }

    static func networkHint(_ level: WebPublishing.NetworkLevel) -> String {
        switch level {
        case .offline: return String(localized: "No external requests [Web Publishing]")
        case .open: return String(localized: "Any HTTPS endpoint [Web Publishing]")
        case .standard, .unknown: return String(localized: "Images, fonts & styles only [Web Publishing]")
        }
    }

    static func networkChipLook(_ level: WebPublishing.NetworkLevel) -> Chip.Look {
        switch level {
        case .open: return .tint(Theme.softTint(Theme.caution), text: Theme.cautionText)
        case .offline: return .neutral
        case .standard, .unknown: return .tint(Theme.softTint(Theme.positive), text: Theme.positive)
        }
    }

    static func networkSymbol(_ level: WebPublishing.NetworkLevel) -> String? {
        level == .open ? Theme.Icon.allowEverything : nil
    }

    static func downloadsLabel(allowed: Bool) -> String {
        allowed
            ? String(localized: "Downloads on [Web Publishing]")
            : String(localized: "Downloads off [Web Publishing]")
    }

    static func statusLabel(for artifact: WebPublishing.Artifact) -> String {
        switch artifact.effectiveStatus {
        case .active: return String(localized: "Active [Web Publishing]")
        case .expired: return String(localized: "Expired [Web Publishing]")
        case .revoked:
            if artifact.revokedByKind == .admin {
                return String(localized: "Forced offline [Web Publishing]")
            }
            return String(localized: "Revoked [Web Publishing]")
        }
    }

    static func statusChipLook(for artifact: WebPublishing.Artifact) -> Chip.Look {
        switch artifact.effectiveStatus {
        case .active: return .tint(Theme.softTint(Theme.positive), text: Theme.positive)
        case .expired: return .tint(Theme.softTint(Theme.caution), text: Theme.cautionText)
        case .revoked: return .tint(Theme.softTint(Theme.danger), text: Theme.danger)
        }
    }

    static func fallbackReasonText(_ reason: WebPublishing.Draft.FallbackReason) -> String {
        switch reason {
        case .globallyPaused:
            return String(localized: "Web publishing is currently paused by the hub admin, so confirmation is required. [Web Publishing]")
        case .unattendedCaller:
            return String(localized: "Unattended requests cannot auto-publish, so confirmation is required. [Web Publishing]")
        case .artifactInactive:
            return String(localized: "This published page is no longer active, so confirmation is required. [Web Publishing]")
        case .autoUpdateDisabled:
            return String(localized: "Auto-update is off for this page, so confirmation is required. [Web Publishing]")
        case .conversationChanged:
            return String(localized: "This update came from a different conversation, so confirmation is required. [Web Publishing]")
        case .networkEscalated:
            return String(localized: "Network access is wider than the live page, so confirmation is required. [Web Publishing]")
        case .downloadsEscalated:
            return String(localized: "Downloads are newly enabled in this update, so confirmation is required. [Web Publishing]")
        case .secretWarning:
            return String(localized: "Possible secret-like content was detected, so confirmation is required. [Web Publishing]")
        case .autoUpdateBlocked, .unknown:
            return String(localized: "Confirmation is required before publishing this update. [Web Publishing]")
        }
    }

    enum OriginContext: Equatable, Sendable {
        case draft
        case published
    }

    static func originLine(for origin: WebPublishing.Origin, context: OriginContext) -> String? {
        guard origin.isAgentSession else { return nil }
        let session = origin.trimmedSessionTitle
        let machine = origin.trimmedMachineName
        switch (context, session, machine) {
        case (.draft, let title?, let computer?):
            return String(localized: "Drafted by Agent session \(title) on \(computer) [Web Publishing]")
        case (.draft, let title?, nil):
            return String(localized: "Drafted by Agent session \(title) [Web Publishing]")
        case (.draft, nil, let computer?):
            return String(localized: "Drafted by an Agent session on \(computer) [Web Publishing]")
        case (.draft, nil, nil):
            return String(localized: "Drafted by an Agent session [Web Publishing]")
        case (.published, let title?, let computer?):
            return String(localized: "Published by Agent session \(title) on \(computer) [Web Publishing]")
        case (.published, let title?, nil):
            return String(localized: "Published by Agent session \(title) [Web Publishing]")
        case (.published, nil, let computer?):
            return String(localized: "Published by an Agent session on \(computer) [Web Publishing]")
        case (.published, nil, nil):
            return String(localized: "Published by an Agent session [Web Publishing]")
        }
    }

    static func originTaskLine(for origin: WebPublishing.Origin) -> String? {
        guard origin.isAgentSession, let task = origin.trimmedTodoTitle else { return nil }
        return String(localized: "Task: \(task) [Web Publishing]")
    }

    static var originOpenSessionAccessibilityHint: String {
        String(localized: "Opens the originating Agent session [Web Publishing]")
    }

    static func autoUpdateOptInTitle(for origin: WebPublishing.Origin) -> String {
        if origin.isAgentSession {
            return String(localized: "Auto-update later edits from this Agent session [Web Publishing]")
        }
        return String(localized: "Auto-update later edits from this conversation [Web Publishing]")
    }

    static func autoUpdateOptInHint(for origin: WebPublishing.Origin) -> String {
        if origin.isAgentSession {
            return String(localized: "Only this exact Agent session on this computer can auto-update this page (rollback supported). Other sessions, widening network access, enabling downloads, or a secret warning will ask for confirmation again. [Web Publishing]")
        }
        return String(localized: "Each auto-update records a version you can roll back. Switching conversations, widening network access, enabling downloads, or triggering a secret warning will ask for confirmation again. [Web Publishing]")
    }

    static func versionKindLabel(_ kind: WebPublishing.Version.Kind) -> String {
        switch kind {
        case .assistantAuto: return String(localized: "Auto-update [Web Publishing]")
        case .agentAuto: return String(localized: "Agent auto-update [Web Publishing]")
        case .agentConfirmed: return String(localized: "Agent session [Web Publishing]")
        case .restore: return String(localized: "Rollback [Web Publishing]")
        case .assistantConfirmed: return String(localized: "Confirmed [Web Publishing]")
        case .owner, .unknown: return String(localized: "Owner [Web Publishing]")
        }
    }

    static func warningLine(_ warning: WebPublishing.Warning) -> String {
        if warning.kind == .secretSuspected {
            let file = warning.file ?? "index.html"
            let line = warning.line ?? 0
            return String(localized: "Possible secret in \(file):\(line) [Web Publishing]")
        }
        let detail = warning.message ?? warning.kind.rawValue
        if let file = warning.file, !file.isEmpty {
            return "\(file): \(detail)"
        }
        return detail
    }

    static func expirySummary(_ expiresAt: Date?) -> String {
        guard let expiresAt else {
            return String(localized: "Long-term [Web Publishing]")
        }
        let formatted = expiresAt.formatted(date: .abbreviated, time: .shortened)
        return String(localized: "Expires \(formatted) [Web Publishing]")
    }

    static func updatedSummary(_ updatedAt: Date) -> String {
        let formatted = updatedAt.formatted(date: .abbreviated, time: .shortened)
        return String(localized: "Updated \(formatted) [Web Publishing]")
    }

    static var linkKeyUnavailableMessage: String {
        String(localized: "Cannot decrypt the saved link because the hub's local sealing key is unavailable or changed. The page is still live; republish it to mint a new copyable link. [Web Publishing]")
    }

    static var permanentDeleteActionLabel: String {
        String(localized: "Delete Permanently [Web Publishing]")
    }

    static var permanentDeleteDialogTitle: String {
        String(localized: "Delete Published Page Permanently? [Web Publishing]")
    }

    static func permanentDeleteDialogMessage(title: String) -> String {
        let displayTitle = title.isEmpty ? String(localized: "Untitled Page [Web Publishing]") : title
        return String(localized: "Permanently delete \"\(displayTitle)\"? All versions and stored files will be removed. Deletion cannot be undone, and the link can never be published again. [Web Publishing]")
    }

    static var permanentDeletedToast: String {
        String(localized: "Published page permanently deleted [Web Publishing]")
    }

    static var permanentDeleteRevisionConflictMessage: String {
        String(localized: "This page changed or was republished elsewhere. The list has been refreshed. [Web Publishing]")
    }

    static var permanentDeleteNotRevokedMessage: String {
        String(localized: "This page is still live or not taken down yet. Take it down before deleting permanently. The list has been refreshed. [Web Publishing]")
    }

    static var permanentDeleteNotFoundMessage: String {
        String(localized: "This published page was already deleted or no longer exists. The list has been refreshed. [Web Publishing]")
    }

    static var permanentDeleteUnsupportedOnHubMessage: String {
        String(localized: "This hub does not support permanent deletion yet. Update the hub and try again. [Web Publishing]")
    }
}
