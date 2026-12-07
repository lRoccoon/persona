import Foundation

/// Structured plain-language ownership and enrollment guidance aligned with Web (#24369).
nonisolated struct AgentSharingGuidance: Equatable, Sendable {
    enum Code: String, Equatable, Sendable {
        case ownershipUnbound = "ownership_unbound"
        case ownerEnrollmentRequired = "owner_enrollment_required"
        case managerOwnerUnbound = "manager_owner_unbound"
        case hubOutdated = "hub_outdated"
    }

    var code: Code
    var title: LocalizedStringResource
    var why: LocalizedStringResource
    var nextStep: LocalizedStringResource

    static func forCode(_ code: String?) -> AgentSharingGuidance? {
        switch code {
        case Code.ownershipUnbound.rawValue:
            return AgentSharingGuidance(
                code: .ownershipUnbound,
                title: "This conversation can't be shared yet [Agent Sharing]",
                why: "Why: This conversation has no verified owner—for example, it was started before your device was enrolled for sharing, or started on your behalf by an assistant or Agent. [Agent Sharing]",
                nextStep: "Next step: Ask an administrator to claim this conversation on the primary hub under Hub Admin › Sharing › Claim sessions, then try sharing again. [Agent Sharing]"
            )
        case Code.ownerEnrollmentRequired.rawValue:
            return AgentSharingGuidance(
                code: .ownerEnrollmentRequired,
                title: "This device isn't enrolled for sharing yet [Agent Sharing]",
                why: "Why: Sharing requires this device's login to be enrolled under a verified sharing owner so only the right owner can create and manage links. [Agent Sharing]",
                nextStep: "Next step: Ask an administrator to enroll this device on the primary hub under Hub Admin › Devices, then refresh. [Agent Sharing]"
            )
        case Code.managerOwnerUnbound.rawValue:
            return AgentSharingGuidance(
                code: .managerOwnerUnbound,
                title: "This assistant isn't bound to a sharing owner yet [Agent Sharing]",
                why: "Why: This hub cannot automatically determine which sharing owner owns this assistant (for example, it has multiple sharing owners or assistants, or an administrator unbound it). Assistant conversations can only be shared after an administrator binds this assistant to its verified sharing owner. [Agent Sharing]",
                nextStep: "Next step: Ask an administrator to open Hub Admin › Sharing › Sharing owners › Assistants on the primary hub and bind this assistant, then select Refresh and try sharing again. [Agent Sharing]"
            )
        case Code.hubOutdated.rawValue:
            return AgentSharingGuidance(
                code: .hubOutdated,
                title: "Your hub needs an update to share assistant conversations [Agent Sharing]",
                why: "Why: This hub is running an older version that doesn't support assistant conversation sharing yet. [Agent Sharing]",
                nextStep: "Next step: Update Persona on the hub to the latest version, then try sharing again. [Agent Sharing]"
            )
        default:
            return nil
        }
    }

    /// Maps structural server/client sharing codes to plain-language localized messages without leaking raw error text.
    static func errorResource(for code: String?) -> LocalizedStringResource {
        guard let code, !code.isEmpty else {
            return "Couldn't load or save sharing. Check the connection and retry. [Agent Sharing]"
        }
        switch code {
        case "ownership_unbound":
            return "This conversation can't be shared yet because it has no verified owner. This usually happens if it was started before your device was enrolled for sharing, or started on your behalf by an assistant or Agent. Ask an administrator to claim it on the primary hub under Hub Admin › Sharing › Claim sessions. [Agent Sharing]"
        case "owner_enrollment_required":
            return "This device isn't enrolled for sharing yet. Ask an administrator to enroll this device on the primary hub under Hub Admin › Devices. [Agent Sharing]"
        case "manager_owner_unbound":
            return "This assistant isn't bound to a sharing owner yet. Ask an administrator to bind it on the primary hub under Hub Admin › Sharing › Sharing owners › Assistants. [Agent Sharing]"
        case "empty_after_filter":
            return "Nothing publishable remains after filtering hidden categories. [Agent Sharing]"
        case "conversation_cleared":
            return "Future sharing paused because the conversation was cleared with /clear. [Agent Sharing]"
        case "conversation_archived":
            return "Future sharing paused because the conversation was archived. [Agent Sharing]"
        case "hub_outdated":
            return "This hub needs an update before assistant conversations can be shared. Update Persona on the hub, then try again. [Agent Sharing]"
        case "not_owner":
            return "Only the verified owner can share this conversation. [Agent Sharing]"
        case "source_unsupported", "source_incomplete":
            return "This kind of conversation can't be shared. [Agent Sharing]"
        case "source_limit":
            return "This conversation exceeds secure sharing limits. [Agent Sharing]"
        case "node_outdated":
            return "Persona on this computer needs an update. [Agent Sharing]"
        case "machine_offline":
            return "This computer is currently unavailable. [Agent Sharing]"
        case "mesh_machine_unsupported":
            return "Sharing isn't available yet for computers connected through another hub. [Agent Sharing]"
        case "source_changed":
            return "The conversation changed while confirming ownership. Reload the preview and try again. [Agent Sharing]"
        case "inspection_changed":
            return "The confirmation preview expired or changed. Reload the preview before confirming. [Agent Sharing]"
        case "ownership_conflict":
            return "This conversation already has a verified owner. Refresh to continue. [Agent Sharing]"
        case "member_hub":
            return "Ownership confirmation is only available on the primary hub. Open this conversation on the primary hub to confirm ownership. [Agent Sharing]"
        case "authority_unavailable":
            return "The authoritative assistant is unavailable. Existing links can still be narrowed or revoked when their original assistant is reachable. [Agent Sharing]"
        case "manager_unsupported":
            return "This assistant doesn't support sharing yet. [Agent Sharing]"
        case "public_origin_unavailable":
            return "An independent HTTP or HTTPS sharing site hasn't been configured. Ask a trusted administrator to configure it before creating links. [Agent Sharing]"
        case "scope_changed":
            return "The connection or assistant changed. Close this sheet and reopen it for the current conversation. [Agent Sharing]"
        case "lost", "creation_uncertain", "creation_already_committed", "idempotency_conflict":
            return "The result may have been lost. Check existing links, revoke any uncertain link, then create a new one. Creation isn't retried automatically. [Agent Sharing]"
        case "unavailable":
            return "Sharing isn't available for this conversation. [Agent Sharing]"
        default:
            if code.contains("conflict") || code.contains("expired") || code.contains("changed") || code.contains("stale") {
                return "Sharing changed elsewhere or the preview expired. Refresh and review a new preview before saving. [Agent Sharing]"
            }
            return "Couldn't load or save sharing. Check the connection and retry. [Agent Sharing]"
        }
    }

    static func errorText(for code: String?) -> String {
        String(localized: errorResource(for: code))
    }

    static func omissionResource(for code: String) -> LocalizedStringResource {
        switch code {
        case "unknown_provenance":
            return "Authorship couldn't be verified [Agent Sharing]"
        case "unfinished_turn":
            return "The turn hadn't finished [Agent Sharing]"
        case "unassociated_execution":
            return "Work not linked to a message [Agent Sharing]"
        case "component_incomplete":
            return "Part of the record was incomplete [Agent Sharing]"
        case "component_limit":
            return "Part of the record was too large [Agent Sharing]"
        case "context_snapshot":
            return "Context snapshots and injected system context [Agent Sharing]"
        case "forwarded_content":
            return "Forwarded originals and attached context [Agent Sharing]"
        case "relayed_turn":
            return "Relayed messages and their replies [Agent Sharing]"
        case "tool_output":
            return "Tool calls, results, and intermediate work [Agent Sharing]"
        case "unattended_turn":
            return "Unattended or background turns [Agent Sharing]"
        case "compaction_summary":
            return "Context compaction summaries [Agent Sharing]"
        case "card_or_approval":
            return "Approval and interactive cards [Agent Sharing]"
        case "delegation_brief":
            return "Internal delegation brief [Agent Sharing]"
        case "incomplete_or_unclosed":
            return "Truncated or unclosed content [Agent Sharing]"
        default:
            return "Other content that can't be shared [Agent Sharing]"
        }
    }

    static func omissionText(for code: String) -> String {
        String(localized: omissionResource(for: code))
    }

    static func omissionLine(for code: String, count: Int?) -> String {
        let label = omissionText(for: code)
        if let count, count > 0 {
            return String(localized: "\(label) (\(count)) [Agent Sharing]")
        }
        return label
    }

    static func pauseReasonResource(for reason: String?) -> LocalizedStringResource {
        switch reason {
        case "conversation_cleared":
            return "Future sharing paused because the conversation was cleared with /clear. Sealed history is kept; review a fresh preview to enable future sharing again. [Agent Sharing]"
        case "conversation_archived":
            return "Future sharing paused because the conversation was archived. Sealed history is kept. [Agent Sharing]"
        case "source_changed":
            return "Future sharing paused because the conversation was edited, rewound, or changed. Sealed history is kept; review a fresh preview to enable future sharing again. [Agent Sharing]"
        default:
            return "The source changed or its limits were reached. Sealed history is kept; review a fresh preview to enable future sharing again. [Agent Sharing]"
        }
    }

    /// Uses the hub's bounded localized HTTP warning when valid, falling back to local copy.
    static func transportWarning(_ raw: String?) -> String {
        if let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty, trimmed.count <= 1000 {
            return trimmed
        }
        return String(localized: "This sharing site uses HTTP. The link and shared content travel without encryption. Someone observing the network may obtain both. HTTPS is recommended. [Agent Sharing]")
    }
}

/// Extension point inside the sharing sheet's ownership flow for delegated-session
/// pending-claim preview and explicit candidate confirmation.
nonisolated enum AgentSharingOwnershipExtensionSlot: Equatable, Sendable {
    case none
    case candidateClaim
}
