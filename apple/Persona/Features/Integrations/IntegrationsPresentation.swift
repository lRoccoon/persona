#if os(iOS) && canImport(PersonaIntegrations)
import Foundation
import PersonaIntegrations
import PersonaWire
import SwiftUI

/// Source/state filter chips in the unified Capabilities catalog (`GET /api/v1/assistant/capabilities`).
nonisolated enum IntegrationSourceFilter: String, CaseIterable, Identifiable, Sendable {
    case all
    case installed
    case builtin
    case attention

    var id: String { rawValue }

    var title: String {
        switch self {
        case .all: String(localized: "All [Integrations Filter]")
        case .installed: String(localized: "Installed [Integrations Filter]")
        case .builtin: String(localized: "Built-in [Integrations Filter]")
        case .attention: String(localized: "Needs attention [Integrations Filter]")
        }
    }
}

/// Source-tab counts computed for the unified Capabilities catalog.
nonisolated struct CapabilitySourceCounts: Equatable, Sendable {
    var all: Int = 0
    var installed: Int = 0
    var builtin: Int = 0
    var attention: Int = 0
    var hasDangerAttention: Bool = false

    func count(for filter: IntegrationSourceFilter) -> Int {
        switch filter {
        case .all: all
        case .installed: installed
        case .builtin: builtin
        case .attention: attention
        }
    }
}

/// Filtered capability rows split into inline primary items and bottom-folded advanced built-ins.
nonisolated struct CapabilityFilteredResult: Equatable, Sendable {
    var primary: [CapabilityCatalogItem] = []
    var advancedBuiltins: [CapabilityCatalogItem] = []

    var isEmpty: Bool { primary.isEmpty && advancedBuiltins.isEmpty }
}

/// Localized plain-language title and description for a built-in module.
nonisolated struct BuiltinModuleCopy: Equatable, Sendable {
    var title: String
    var description: String
}

/// Presentation metadata for one declared capability contribution point.
nonisolated struct CapabilityContributionPresentation: Equatable, Sendable {
    var symbol: String
    var label: String
}

/// Capability filter chips in the legacy projected Integrations catalog (`docs/design/DESIGN_SYSTEM.md`).
nonisolated enum IntegrationCatalogFilter: String, CaseIterable, Identifiable, Sendable {
    case all
    case channels
    case data
    case tools

    var id: String { rawValue }

    var title: String {
        switch self {
        case .all: String(localized: "All [Integrations Filter]")
        case .channels: String(localized: "Chat channels [Integrations Filter]")
        case .data: String(localized: "Data sources [Integrations Filter]")
        case .tools: String(localized: "Tools & appearance [Integrations Filter]")
        }
    }

    func count(in counts: IntegrationCounts) -> Int {
        switch self {
        case .all: counts.all
        case .channels: counts.channels
        case .data: counts.data
        case .tools: counts.tools
        }
    }

    func matches(_ item: IntegrationCatalogItem) -> Bool {
        switch self {
        case .all: true
        case .channels: item.capabilities.contains(.channels)
        case .data: item.capabilities.contains(.data)
        case .tools: item.capabilities.contains(.tools)
        }
    }
}

/// Semantic tone for integration status badges and alerts.
nonisolated enum IntegrationStatusTone: Equatable, Sendable {
    case positive
    case caution
    case danger
    case neutral

    var color: Color {
        switch self {
        case .positive: Theme.positive
        case .caution: Theme.caution
        case .danger: Theme.danger
        case .neutral: Theme.Hue.gray
        }
    }

    var textColor: Color {
        switch self {
        case .positive: Theme.positive
        case .caution: Theme.cautionText
        case .danger: Theme.danger
        case .neutral: .secondary
        }
    }
}

nonisolated struct IntegrationStatusPresentation: Equatable, Sendable {
    var text: String
    var tone: IntegrationStatusTone
}

/// Pure presentation helpers for projected catalog items, sections, legacy fallback rows and failures.
nonisolated enum IntegrationsPresentation {
    static func isPersonaAppRef(_ ref: IntegrationRef) -> Bool {
        ref.kind == .channel && ref.id.rawValue == "apps"
    }

    static func isPersonaAppRef(_ ref: CapabilityRef) -> Bool {
        ref.kind == .channel && ref.id.rawValue == "apps"
    }

    // MARK: - Unified Capabilities Catalog v1 presentation

    /// Returns server-ordered, deduplicated categories with `count > 0`.
    static func visibleCategories(from categories: [IntegrationCategoryMeta]) -> [IntegrationCategoryMeta] {
        var seen: Set<IntegrationCategoryID> = []
        var out: [IntegrationCategoryMeta] = []
        for meta in categories.sorted(by: { lhs, rhs in
            if lhs.order != rhs.order { return lhs.order < rhs.order }
            return lhs.id.rawValue < rhs.id.rawValue
        }) {
            guard meta.count > 0, !meta.id.rawValue.isEmpty, seen.insert(meta.id).inserted else { continue }
            out.append(meta)
        }
        return out
    }

    /// Maps a server-provided category icon token to a semantic `Theme.Icon` symbol,
    /// degrading any unknown or missing token to a generic SF Symbol without failing.
    static func categorySymbol(for icon: String?) -> String {
        guard let raw = icon?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else {
            return Theme.Icon.label
        }
        switch raw {
        case "channels", "chat", "messages": return Theme.Icon.channels
        case "archive", "data", "database": return Theme.Icon.archive
        case "byApp", "apps", "grid": return Theme.Icon.byApp
        case "skills", "sparkles", "tools": return Theme.Icon.skills
        case "recording", "mic", "voice", "media": return Theme.Icon.recording
        case "model", "models", "sliders", "cpu": return Theme.Icon.model
        case "lightMode", "sun", "appearance", "theme", "palette": return Theme.Icon.lightMode
        case "machine", "devices", "computer", "phone": return Theme.Icon.machine
        case "diagnostics", "activity", "governance", "shield": return Theme.Icon.diagnostics
        case "mail", "envelope": return Theme.Icon.mail
        case "calendar": return Theme.Icon.calendarView
        case "globe", "web": return Theme.Icon.web
        case "terminal": return Theme.Icon.terminal
        case "bell", "notifications": return Theme.Icon.unmute
        case "plug", "extensions": return Theme.Icon.plugins
        case "folder": return Theme.Icon.folder
        case "book", "knowledge": return Theme.Icon.knowledge
        case "heart", "health": return Theme.Icon.health
        default: return Theme.Icon.label
        }
    }

    /// True for marketplace or user-configured extensions (not built-in modules/services/extensions).
    static func isInstalledExtension(_ item: CapabilityCatalogItem) -> Bool {
        item.origin == .installedExtension || item.origin == .configuredExtension
    }

    /// True for built-in modules, services, built-in extensions, compiled built-in connectors, and Persona Apps.
    static func isBuiltinCapability(_ item: CapabilityCatalogItem) -> Bool {
        switch item.origin {
        case .builtinModule, .builtinService, .builtinExtension:
            return true
        case .standaloneConnector:
            return item.moduleLifecycle?.compiled == true
        case .standaloneChannel:
            return isPersonaAppRef(item.ref)
        default:
            return false
        }
    }

    /// Highest alert tone for a capability item; unconfigured (`needs_setup`) and off (`module_off` / `disabled`) items are neutral.
    static func alertTone(for item: CapabilityCatalogItem) -> IntegrationStatusTone? {
        let state = item.availability.state
        let isNeutralState = state == .needsSetup || state == .disabled || state == .moduleOff
        if !isNeutralState {
            let status = status(for: item.availability, ref: item.ref, moduleLifecycle: item.moduleLifecycle)
            if status.tone == .danger { return .danger }
            if status.tone == .caution { return .caution }
        }
        if item.relationshipIssue != nil { return .caution }
        if item.moduleLifecycle?.compiled == true && item.moduleLifecycle?.restartRequired == true {
            return .caution
        }
        return nil
    }

    /// Computes source-filter counts across all items in a capability catalog.
    static func capabilitySourceCounts(in items: [CapabilityCatalogItem]) -> CapabilitySourceCounts {
        var counts = CapabilitySourceCounts(all: items.count)
        for item in items {
            if isInstalledExtension(item) { counts.installed += 1 }
            if isBuiltinCapability(item) { counts.builtin += 1 }
            if let tone = alertTone(for: item) {
                counts.attention += 1
                if tone == .danger { counts.hasDangerAttention = true }
            }
        }
        return counts
    }

    /// Human-readable localized title and description for all 22 built-in server modules, aligned with Web.
    static func builtinModuleCopy(for moduleID: String?) -> BuiltinModuleCopy? {
        guard let moduleID else { return nil }
        switch moduleID {
        case "briefing":
            return .init(
                title: String(localized: "Daily Briefing [Integrations Module]"),
                description: String(localized: "Summarizes your schedule, unread messages, and to-dos into a daily digest. [Integrations Module]")
            )
        case "cache-monitor":
            return .init(
                title: String(localized: "Cache Diagnostics [Integrations Module]"),
                description: String(localized: "Inspect cache efficiency and resource usage across assistants to diagnose performance. [Integrations Module]")
            )
        case "computer-use":
            return .init(
                title: String(localized: "Computer Use [Integrations Module]"),
                description: String(localized: "Let your assistant operate the browser and computer apps on your computers to get tasks done. [Integrations Module]")
            )
        case "engines-extra":
            return .init(
                title: String(localized: "Extra Terminal Engines [Integrations Module]"),
                description: String(localized: "Enable additional terminal and command-line collaboration engines on connected computers. [Integrations Module]")
            )
        case "execution-pools":
            return .init(
                title: String(localized: "Execution Pools [Integrations Module]"),
                description: String(localized: "Group computers and shared gateways into reusable pools for flexible task placement. [Integrations Module]")
            )
        case "github":
            return .init(
                title: String(localized: "GitHub [Integrations Module]"),
                description: String(localized: "Sync repositories, pull requests, and check updates into your Inbox. [Integrations Module]")
            )
        case "health":
            return .init(
                title: String(localized: "Health Tracking [Integrations Module]"),
                description: String(localized: "Track water intake, nutrition, and workouts with gentle daily reminders. [Integrations Module]")
            )
        case "imessage":
            return .init(
                title: String(localized: "Messages (iMessage) [Integrations Module]"),
                description: String(localized: "Read and sync Messages through a connected Mac to organize important conversations. [Integrations Module]")
            )
        case "knowledge-history":
            return .init(
                title: String(localized: "Knowledge History Import [Integrations Module]"),
                description: String(localized: "Import past documents and conversations into your knowledge base for richer context. [Integrations Module]")
            )
        case "lark":
            return .init(
                title: String(localized: "Feishu Bot [Integrations Module]"),
                description: String(localized: "Chat with Persona in Feishu or Lark, pair your account, and manage notifications and group topics. [Integrations Module]")
            )
        case "mail":
            return .init(
                title: String(localized: "Mail [Integrations Module]"),
                description: String(localized: "Connect email accounts so Persona can read, search, and organize important mail in your Inbox. [Integrations Module]")
            )
        case "office":
            return .init(
                title: String(localized: "Office Documents [Integrations Module]"),
                description: String(localized: "Preview and work with Word, Excel, and PowerPoint files directly in Persona. [Integrations Module]")
            )
        case "personal-todos":
            return .init(
                title: String(localized: "Personal To-dos [Integrations Module]"),
                description: String(localized: "Capture personal tasks and reminders to stay on top of priorities and follow-ups. [Integrations Module]")
            )
        case "phone-extra":
            return .init(
                title: String(localized: "iPhone Integration [Integrations Module]"),
                description: String(localized: "Connect with your paired iPhone after approval to use reminders, calendars, and device actions. [Integrations Module]")
            )
        case "recording":
            return .init(
                title: String(localized: "Meeting Recording & Notes [Integrations Module]"),
                description: String(localized: "Record meetings, transcribe speech in real time, and summarize notes and action items. [Integrations Module]")
            )
        case "screen-share":
            return .init(
                title: String(localized: "Screen Sharing [Integrations Module]"),
                description: String(localized: "Share a computer screen so your assistant can view context and help in real time. [Integrations Module]")
            )
        case "second-opinion":
            return .init(
                title: String(localized: "Second Opinion [Integrations Module]"),
                description: String(localized: "Get a second perspective on important plans and decisions before moving forward. [Integrations Module]")
            )
        case "task-workspace":
            return .init(
                title: String(localized: "Task Workspace [Integrations Module]"),
                description: String(localized: "Organize multi-step tasks, goals, and parallel progress in one unified workspace. [Integrations Module]")
            )
        case "voice":
            return .init(
                title: String(localized: "Live Voice [Integrations Module]"),
                description: String(localized: "Have natural, real-time voice conversations with Persona and live captions. [Integrations Module]")
            )
        case "volc":
            return .init(
                title: String(localized: "Volcengine Speech [Integrations Module]"),
                description: String(localized: "Provides speech recognition and synthesis powered by Volcengine for voice and transcription. [Integrations Module]")
            )
        case "web-publishing":
            return .init(
                title: String(localized: "Web Publishing [Integrations Module]"),
                description: String(localized: "Publish notes and reports as shareable web pages with one step. [Integrations Module]")
            )
        case "weekly-review":
            return .init(
                title: String(localized: "Weekly Review [Integrations Module]"),
                description: String(localized: "Automatically recaps your weekly highlights, completed work, and takeaways page by page. [Integrations Module]")
            )
        default:
            return nil
        }
    }

    /// Resolves display title for a capability item, applying plain-language built-in copy only to built-in items
    /// while preserving official/installed extension names.
    static func displayTitle(for item: CapabilityCatalogItem) -> String {
        if isBuiltinCapability(item) {
            let moduleID = item.moduleLifecycle?.moduleId.rawValue ?? (item.ref.kind == .builtinModule ? item.ref.id.rawValue : nil)
            if let copy = builtinModuleCopy(for: moduleID) {
                return copy.title
            }
        }
        let trimmed = item.name.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? item.ref.id.rawValue : trimmed
    }

    /// Resolves display description for a capability item.
    static func displayDescription(for item: CapabilityCatalogItem) -> String? {
        if isBuiltinCapability(item) {
            let moduleID = item.moduleLifecycle?.moduleId.rawValue ?? (item.ref.kind == .builtinModule ? item.ref.id.rawValue : nil)
            if let copy = builtinModuleCopy(for: moduleID) {
                return copy.description
            }
        }
        let trimmed = item.description?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return trimmed.isEmpty ? nil : trimmed
    }

    /// Concise row subtitle for a capability item.
    static func subtitle(
        for item: CapabilityCatalogItem,
        categoryLabels: [IntegrationCategoryID: String] = [:]
    ) -> String {
        if let lifecycle = item.moduleLifecycle, lifecycle.compiled, lifecycle.restartRequired {
            return String(localized: "Changes take effect after restarting this assistant. [Integrations]")
        }
        if let reason = item.moduleLifecycle?.reason?.rawValue.trimmingCharacters(in: .whitespacesAndNewlines), !reason.isEmpty {
            return reason
        }
        if let description = displayDescription(for: item) {
            return description
        }
        if isPersonaAppRef(item.ref) {
            return String(localized: "Works automatically across your Persona apps. [Integrations]")
        }
        let labels = item.categories.compactMap { categoryLabels[$0] }
        return labels.joined(separator: " · ")
    }

    /// Matches a capability item against multi-token search across localized title, raw name, IDs, description, and category labels.
    static func matchesSearch(
        _ item: CapabilityCatalogItem,
        query rawQuery: String,
        categoryLabels: [IntegrationCategoryID: String]
    ) -> Bool {
        let trimmed = rawQuery.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !trimmed.isEmpty else { return true }
        let tokens = trimmed.split(whereSeparator: \.isWhitespace).map(String.init)
        guard !tokens.isEmpty else { return true }
        var parts: [String] = [
            displayTitle(for: item),
            item.name,
            item.ref.id.rawValue,
            item.moduleLifecycle?.moduleId.rawValue ?? "",
            displayDescription(for: item) ?? "",
            item.description ?? "",
        ]
        for catID in item.categories {
            parts.append(catID.rawValue)
            if let label = categoryLabels[catID] {
                parts.append(label)
            }
        }
        let haystack = parts.joined(separator: " ").lowercased()
        return tokens.allSatisfy { haystack.contains($0) }
    }

    /// Filters capability items by source tab, open server category, and search query,
    /// folding `tier == .advanced` built-in items into `advancedBuiltins` only in the unfiltered default All view.
    static func filteredCapabilities(
        from catalog: CapabilityCatalog,
        source: IntegrationSourceFilter,
        category: IntegrationCategoryID?,
        query: String
    ) -> CapabilityFilteredResult {
        let categoryLabels = Dictionary(
            catalog.categories.map { ($0.id, $0.label) },
            uniquingKeysWith: { first, _ in first }
        )
        let trimmedQuery = query.trimmingCharacters(in: .whitespacesAndNewlines)
        let matching = catalog.items.filter { item in
            switch source {
            case .all: break
            case .installed: guard isInstalledExtension(item) else { return false }
            case .builtin: guard isBuiltinCapability(item) else { return false }
            case .attention: guard alertTone(for: item) != nil else { return false }
            }
            if let category, !item.categories.contains(category) {
                return false
            }
            if !trimmedQuery.isEmpty && !matchesSearch(item, query: trimmedQuery, categoryLabels: categoryLabels) {
                return false
            }
            return true
        }
        let shouldFoldAdvanced = source == .all && category == nil && trimmedQuery.isEmpty
        guard shouldFoldAdvanced else {
            return CapabilityFilteredResult(primary: matching, advancedBuiltins: [])
        }
        var primary: [CapabilityCatalogItem] = []
        var advanced: [CapabilityCatalogItem] = []
        for item in matching {
            if item.tier == .advanced && isBuiltinCapability(item) && alertTone(for: item) == nil {
                advanced.append(item)
            } else {
                primary.append(item)
            }
        }
        return CapabilityFilteredResult(primary: primary, advancedBuiltins: advanced)
    }

    static func status(
        for availability: CapabilityAvailability,
        ref: CapabilityRef? = nil,
        moduleLifecycle: CapabilityModuleLifecycle? = nil
    ) -> IntegrationStatusPresentation {
        if let ref, isPersonaAppRef(ref), availability.state == .readOnly || availability.state == .available {
            return .init(text: String(localized: "Included by default [Integrations]"), tone: .positive)
        }
        switch availability.state {
        case .available:
            return .init(text: String(localized: "Available [Integrations]"), tone: .positive)
        case .needsSetup:
            return .init(text: String(localized: "Needs setup [Integrations]"), tone: .caution)
        case .disabled:
            return .init(text: String(localized: "Off [Integrations]"), tone: .neutral)
        case .moduleOff:
            if let lifecycle = moduleLifecycle, !lifecycle.compiled {
                return .init(text: String(localized: "Not in build [Integrations]"), tone: .neutral)
            }
            return .init(text: String(localized: "Turned off [Integrations]"), tone: .neutral)
        case .readOnly:
            return .init(text: String(localized: "Read-only [Integrations]"), tone: .neutral)
        case .unavailable:
            switch availability.reason {
            case .rateLimited:
                return .init(text: String(localized: "Rate limited [Integrations]"), tone: .caution)
            case .notConnected:
                return .init(text: String(localized: "Not connected [Integrations]"), tone: .caution)
            case .runtimeError:
                return .init(text: String(localized: "Error [Integrations]"), tone: .danger)
            case .incompatible:
                return .init(text: String(localized: "Incompatible [Integrations]"), tone: .danger)
            case .noPermission:
                return .init(text: String(localized: "No permission [Integrations]"), tone: .danger)
            case .signedOut:
                return .init(text: String(localized: "Signed out [Integrations]"), tone: .caution)
            default:
                return .init(text: String(localized: "Unavailable [Integrations]"), tone: .danger)
            }
        case .unknown:
            return .init(text: String(localized: "Unavailable [Integrations]"), tone: .neutral)
        }
    }

    static func originLabel(_ origin: CapabilityOrigin) -> String? {
        switch origin {
        case .builtinModule, .builtinService, .builtinExtension: String(localized: "Built-in [Integrations]")
        case .installedExtension: String(localized: "Extension [Integrations]")
        case .configuredExtension: String(localized: "Configured [Integrations]")
        case .standaloneChannel: String(localized: "Channel [Integrations]")
        case .standaloneConnector: String(localized: "Connector [Integrations]")
        case .standalonePushSource: String(localized: "Push source [Integrations]")
        case .standaloneSubscription: String(localized: "Subscription [Integrations]")
        case .unknown: nil
        }
    }

    static func brand(for ref: CapabilityRef) -> String? {
        switch ref.id.rawValue {
        case "feishu", "feishu-bot", "lark", "lark_agent": Theme.Brand.lark
        case "telegram": Theme.Brand.telegram
        case "github": Theme.Brand.github
        default: nil
        }
    }

    static func symbol(
        for item: CapabilityCatalogItem,
        categoryIcons: [IntegrationCategoryID: String] = [:]
    ) -> String {
        let moduleID = item.moduleLifecycle?.moduleId.rawValue ?? item.ref.id.rawValue
        switch moduleID {
        case "briefing": return Theme.Icon.today
        case "cache-monitor": return Theme.Icon.pluginGauge
        case "engines-extra": return Theme.Icon.terminal
        case "execution-pools": return Theme.Icon.hubGroup
        case "health": return Theme.Icon.health
        case "imessage": return Theme.Icon.messagesApp
        case "knowledge-history": return Theme.Icon.knowledge
        case "lark", "feishu-bot": return Theme.Icon.chatBot
        case "mail": return Theme.Icon.mail
        case "office": return Theme.Icon.document
        case "personal-todos": return Theme.Icon.todo
        case "phone-extra", "iphone": return Theme.Icon.phone
        case "recording": return Theme.Icon.recording
        case "screen-share": return Theme.Icon.screen
        case "second-opinion": return Theme.Icon.ai
        case "task-workspace": return Theme.Icon.space
        case "voice": return Theme.Icon.voiceChannel
        case "volc": return Theme.Icon.answersAloud
        case "web-publishing": return Theme.Icon.web
        case "weekly-review": return Theme.Icon.calendarView
        default: break
        }
        switch item.ref.kind {
        case .channel: return Theme.Icon.channels
        case .connector: return Theme.Icon.connectors
        case .extension: return Theme.Icon.plugins
        case .pushSource, .subscription: return Theme.Icon.subscriptions
        case .service: return Theme.Icon.integrations
        case .builtinModule, .unknown:
            if let first = item.categories.first, let icon = categoryIcons[first] {
                return categorySymbol(for: icon)
            }
            return Theme.Icon.integrations
        }
    }

    static func relationshipIssueText(_ issue: CapabilityRelationshipIssue) -> String? {
        switch issue {
        case .ambiguousOwner: String(localized: "Owned by more than one integration. Review its sections carefully. [Integrations]")
        case .ownerMissing: String(localized: "Its owning integration is missing on this assistant. [Integrations]")
        case .ownerUnavailable: String(localized: "Its owning integration is currently unavailable. [Integrations]")
        case .ownerConflict: String(localized: "Conflicts with another integration on this assistant. [Integrations]")
        case .unknown: nil
        }
    }

    static func isSectionReadable(_ section: CapabilitySection) -> Bool {
        if case .unknown = section.availability.state { return false }
        return section.availability.state != .moduleOff && section.availability.reason != .readFailed
    }

    static func isSectionEditable(_ section: CapabilitySection) -> Bool {
        isSectionReadable(section) && section.edit == .settings && section.availability.state != .readOnly
    }

    static func sectionTitle(_ kind: CapabilitySectionKind) -> String? {
        switch kind {
        case .connection: String(localized: "Account & connection [Integrations Section]")
        case .routing: String(localized: "Chat & delivery [Integrations Section]")
        case .configuration: String(localized: "Extension settings [Integrations Section]")
        case .unknown: nil
        }
    }

    static func sectionSymbol(_ kind: CapabilitySectionKind) -> String {
        switch kind {
        case .connection: Theme.Icon.connectors
        case .routing: Theme.Icon.channels
        case .configuration: Theme.Icon.options
        case .unknown: Theme.Icon.integrations
        }
    }

    static func owningPage(
        for ref: CapabilityRef,
        sectionKind: CapabilitySectionKind? = nil,
        manager: String?
    ) -> SettingsPage? {
        switch ref.kind {
        case .extension:
            return .plugin(ref.id.rawValue, manager: manager)
        case .channel:
            return .channel(ref.id.rawValue, manager: manager)
        case .connector:
            switch ref.id.rawValue {
            case "mail": return .mail(manager: manager)
            case "feishu", "lark": return .feishu(manager: manager)
            default: return .connector(ref.id.rawValue, manager: manager)
            }
        case .service:
            switch ref.id.rawValue {
            case "mail": return .mail(manager: manager)
            case "feishu-bot": return .feishuBot
            case "lark": return .feishu(manager: manager)
            default: return nil
            }
        case .pushSource, .subscription:
            return .subscriptions(state: nil, manager: manager)
        case .builtinModule:
            switch ref.id.rawValue {
            case "health": return .health
            case "recording": return .meetings
            case "web-publishing": return .publishedPages
            default: return nil
            }
        case .unknown:
            return nil
        }
    }

    /// Maps a declared contribution point ID to a semantic icon and localized label, with graceful unknown fallback.
    static func contributionDisplay(for point: CapabilityContributionPointID) -> CapabilityContributionPresentation {
        switch point.rawValue {
        case "mcp_tools": return .init(symbol: Theme.Icon.ai, label: String(localized: "Assistant tools (MCP) [Integrations Contrib]"))
        case "tools": return .init(symbol: Theme.Icon.ai, label: String(localized: "Tools [Integrations Contrib]"))
        case "hub_routes": return .init(symbol: Theme.Icon.link, label: String(localized: "API routes [Integrations Contrib]"))
        case "api": return .init(symbol: Theme.Icon.link, label: String(localized: "API endpoints [Integrations Contrib]"))
        case "shell_places": return .init(symbol: Theme.Icon.allMachines, label: String(localized: "Navigation & pages [Integrations Contrib]"))
        case "ui": return .init(symbol: Theme.Icon.space, label: String(localized: "Interface pages [Integrations Contrib]"))
        case "background_jobs": return .init(symbol: Theme.Icon.recurring, label: String(localized: "Background tasks [Integrations Contrib]"))
        case "schedules": return .init(symbol: Theme.Icon.time, label: String(localized: "Scheduled runs [Integrations Contrib]"))
        case "skills": return .init(symbol: Theme.Icon.speed, label: String(localized: "Skills [Integrations Contrib]"))
        case "settings": return .init(symbol: Theme.Icon.settings, label: String(localized: "Settings [Integrations Contrib]"))
        case "prompt_sections": return .init(symbol: Theme.Icon.knowledge, label: String(localized: "Assistant instructions [Integrations Contrib]"))
        case "chat_card_kinds": return .init(symbol: Theme.Icon.space, label: String(localized: "Chat cards [Integrations Contrib]"))
        case "composer_actions": return .init(symbol: Theme.Icon.add, label: String(localized: "Composer actions [Integrations Contrib]"))
        case "chat_accessories": return .init(symbol: Theme.Icon.conversation, label: String(localized: "Chat controls [Integrations Contrib]"))
        case "channel", "channel_kinds": return .init(symbol: Theme.Icon.channels, label: String(localized: "Channels [Integrations Contrib]"))
        case "connectors": return .init(symbol: Theme.Icon.connectors, label: String(localized: "Connectors [Integrations Contrib]"))
        case "node_programs": return .init(symbol: Theme.Icon.machine, label: String(localized: "Computer tools [Integrations Contrib]"))
        case "push_categories", "notification_categories": return .init(symbol: Theme.Icon.unmute, label: String(localized: "Notifications [Integrations Contrib]"))
        case "db_migrations": return .init(symbol: Theme.Icon.archive, label: String(localized: "Data storage [Integrations Contrib]"))
        case "i18n_namespaces": return .init(symbol: Theme.Icon.web, label: String(localized: "Language resources [Integrations Contrib]"))
        case "frame_handlers": return .init(symbol: Theme.Icon.monitor, label: String(localized: "Realtime handlers [Integrations Contrib]"))
        case "transcription": return .init(symbol: Theme.Icon.dictate, label: String(localized: "Speech transcription [Integrations Contrib]"))
        case "tts": return .init(symbol: Theme.Icon.answersAloud, label: String(localized: "Speech synthesis [Integrations Contrib]"))
        case "voice": return .init(symbol: Theme.Icon.voiceChannel, label: String(localized: "Voice [Integrations Contrib]"))
        case "theme", "themes": return .init(symbol: Theme.Icon.lightMode, label: String(localized: "Themes [Integrations Contrib]"))
        default:
            let readable = point.rawValue
                .replacingOccurrences(of: "_", with: " ")
                .replacingOccurrences(of: "-", with: " ")
                .trimmingCharacters(in: .whitespacesAndNewlines)
            let label: String
            if let first = readable.first {
                label = first.uppercased() + readable.dropFirst()
            } else {
                label = point.rawValue
            }
            return .init(symbol: Theme.Icon.label, label: label)
        }
    }

    /// True when a capability's declared contributions are currently inactive on this assistant.
    static func areContributionsInactive(for item: CapabilityCatalogItem) -> Bool {
        if let lifecycle = item.moduleLifecycle {
            return !lifecycle.loaded
        }
        return item.availability.state == .moduleOff || item.availability.state == .disabled
    }

    enum ExtensionArrayControlKind: Equatable, Sendable {
        case machineSwitches
        case enumMultiSelect
        case stringList
        case preservedEntries
    }

    /// Selects the schema-appropriate editor control for an `array` extension field so enum choices, machine lists,
    /// and structured entry lists never degrade to a free-text string list.
    static func arrayControlKind(_ field: ExtensionField, value: JSONValue?) -> ExtensionArrayControlKind {
        guard field.type == "array", !field.isEntryList else { return .preservedEntries }
        if field.items?.format == "machine" { return .machineSwitches }
        if let choices = field.items?.enum, !choices.isEmpty { return .enumMultiSelect }
        if let itemType = field.items?.type, itemType != "string" { return .preservedEntries }
        if let array = value?.array, array.contains(where: { $0.string == nil }) { return .preservedEntries }
        return .stringList
    }

    /// True only for plain string arrays; enum choices, machine lists, entry lists, and object arrays keep their own controls.
    static func isEditableStringList(_ field: ExtensionField, value: JSONValue?) -> Bool {
        arrayControlKind(field, value: value) == .stringList
    }

    /// True when any field (or nested object child) declares a launcher picker (`format == "launcher"`), or a model
    /// picker that names its launcher (#26266).
    static func hasLauncherPickerField(_ fields: [ExtensionField]) -> Bool {
        fields.contains { field in
            field.picksLauncher
                || field.picksModel
                || hasLauncherPickerField(field.fields ?? [])
                || hasLauncherPickerField(field.items?.fields ?? [])
        }
    }

    static func filteredItems(
        from catalog: IntegrationCatalog,
        filter: IntegrationCatalogFilter
    ) -> [IntegrationCatalogItem] {
        guard filter != .all else { return catalog.items }
        return catalog.items.filter { filter.matches($0) }
    }

    static func status(
        for availability: IntegrationAvailability,
        ref: IntegrationRef? = nil
    ) -> IntegrationStatusPresentation {
        if let ref, isPersonaAppRef(ref), availability.state == .readOnly || availability.state == .available {
            return .init(text: String(localized: "Included by default [Integrations]"), tone: .positive)
        }
        switch availability.state {
        case .available:
            return .init(text: String(localized: "Available [Integrations]"), tone: .positive)
        case .needsSetup:
            return .init(text: String(localized: "Needs setup [Integrations]"), tone: .caution)
        case .disabled:
            return .init(text: String(localized: "Off [Integrations]"), tone: .neutral)
        case .moduleOff:
            return .init(text: String(localized: "Module off [Integrations]"), tone: .neutral)
        case .readOnly:
            return .init(text: String(localized: "Read-only [Integrations]"), tone: .neutral)
        case .unavailable:
            switch availability.reason {
            case .rateLimited:
                return .init(text: String(localized: "Rate limited [Integrations]"), tone: .caution)
            case .notConnected:
                return .init(text: String(localized: "Not connected [Integrations]"), tone: .caution)
            case .runtimeError:
                return .init(text: String(localized: "Error [Integrations]"), tone: .danger)
            case .incompatible:
                return .init(text: String(localized: "Incompatible [Integrations]"), tone: .danger)
            default:
                return .init(text: String(localized: "Unavailable [Integrations]"), tone: .danger)
            }
        case .unknown:
            return .init(text: String(localized: "Unavailable [Integrations]"), tone: .neutral)
        }
    }

    static func originLabel(_ origin: IntegrationOrigin) -> String? {
        switch origin {
        case .builtinService, .builtinExtension: String(localized: "Built-in [Integrations]")
        case .installedExtension: String(localized: "Extension [Integrations]")
        case .configuredExtension: String(localized: "Configured [Integrations]")
        case .standaloneChannel: String(localized: "Channel [Integrations]")
        case .standaloneConnector: String(localized: "Connector [Integrations]")
        case .standalonePushSource: String(localized: "Push source [Integrations]")
        case .standaloneSubscription: String(localized: "Subscription [Integrations]")
        case .unknown: nil
        }
    }

    static func capabilityLabel(_ capability: IntegrationFilterCapability) -> String? {
        switch capability {
        case .channels: String(localized: "Chat channels [Integrations Filter]")
        case .data: String(localized: "Data sources [Integrations Filter]")
        case .tools: String(localized: "Tools & appearance [Integrations Filter]")
        case .unknown: nil
        }
    }

    static func symbol(for item: IntegrationCatalogItem) -> String {
        switch item.ref.kind {
        case .channel: Theme.Icon.channels
        case .connector: Theme.Icon.connectors
        case .extension: Theme.Icon.plugins
        case .pushSource, .subscription: Theme.Icon.subscriptions
        case .service:
            switch item.ref.id.rawValue {
            case "mail": Theme.Icon.mail
            case "feishu-bot", "lark": Theme.Icon.chatBot
            default: Theme.Icon.integrations
            }
        case .unknown: Theme.Icon.integrations
        }
    }

    static func brand(for ref: IntegrationRef) -> String? {
        switch ref.id.rawValue {
        case "feishu", "feishu-bot", "lark", "lark_agent": Theme.Brand.lark
        case "telegram": Theme.Brand.telegram
        default: nil
        }
    }

    static func subtitle(for item: IntegrationCatalogItem) -> String {
        if let issues = item.capabilityAvailability?.filter({ $0.availability.state != .available }), !issues.isEmpty {
            let parts = issues.compactMap { entry -> String? in
                guard let name = capabilityLabel(entry.capability) else { return nil }
                let state = status(for: entry.availability).text
                return String(localized: "\(name): \(state) [Integrations]")
            }
            if !parts.isEmpty { return parts.joined(separator: " · ") }
        }
        if isPersonaAppRef(item.ref) {
            return String(localized: "Works automatically across your Persona apps. [Integrations]")
        }
        let labels = item.capabilities.compactMap(capabilityLabel)
        return labels.joined(separator: " · ")
    }

    static func subscriptionAlertText(_ alert: IntegrationSubscriptionAlert) -> (badge: String, detail: String, tone: IntegrationStatusTone) {
        let stateText: String
        switch alert.state {
        case .failing: stateText = String(localized: "Failing [Integrations Alert]")
        case .needsRecipe: stateText = String(localized: "Needs setup [Integrations]")
        case .rateLimited: stateText = String(localized: "Rate limited [Integrations]")
        case .notConnected: stateText = String(localized: "Not connected [Integrations]")
        case .unknown: stateText = String(localized: "Needs attention [Integrations Alert]")
        }
        let tone: IntegrationStatusTone = alert.state == .failing ? .danger : .caution
        let badge = alert.count > 1 ? String(localized: "\(alert.count) alerts [Integrations Alert]") : stateText
        let label = alert.label?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let message = alert.message?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let detail: String
        if !label.isEmpty, !message.isEmpty {
            detail = "\(label): \(message)"
        } else if !label.isEmpty {
            detail = "\(label) · \(stateText)"
        } else if !message.isEmpty {
            detail = message
        } else {
            detail = stateText
        }
        return (badge, detail, tone)
    }

    static func relationshipIssueText(_ issue: IntegrationRelationshipIssue) -> String? {
        switch issue {
        case .ambiguousOwner: String(localized: "Owned by more than one integration. Review its sections carefully. [Integrations]")
        case .ownerMissing: String(localized: "Its owning integration is missing on this assistant. [Integrations]")
        case .ownerUnavailable: String(localized: "Its owning integration is currently unavailable. [Integrations]")
        case .ownerConflict: String(localized: "Conflicts with another integration on this assistant. [Integrations]")
        case .unknown: nil
        }
    }

    static func sourceErrors(in availability: [IntegrationSourceAvailability]) -> [String] {
        availability.compactMap { entry in
            guard entry.availability.reason == .readFailed else { return nil }
            if entry.source == .service, entry.ref?.id.rawValue == "mail" {
                return String(localized: "Mail [Mail Views 730752]")
            }
            if entry.source == .service, entry.ref?.id.rawValue == "feishu-bot" {
                return String(localized: "Lark Bot")
            }
            switch entry.source {
            case .extensions: return String(localized: "Extensions")
            case .channels: return String(localized: "Channels")
            case .connectors: return String(localized: "Connectors")
            case .subscriptions: return String(localized: "Inbox Sources")
            case .service: return String(localized: "Built-in [Integrations]")
            case .unknown: return nil
            }
        }
    }

    static func isSectionReadable(_ section: IntegrationSection) -> Bool {
        if case .unknown = section.availability.state { return false }
        return section.availability.state != .moduleOff && section.availability.reason != .readFailed
    }

    static func isSectionEditable(_ section: IntegrationSection) -> Bool {
        isSectionReadable(section) && section.edit == .settings && section.availability.state != .readOnly
    }

    static func sectionTitle(_ kind: IntegrationSectionKind) -> String? {
        switch kind {
        case .connection: String(localized: "Account & connection [Integrations Section]")
        case .conversationAndPush: String(localized: "Chat & delivery [Integrations Section]")
        case .inboxAndSync: String(localized: "Inbox & sync [Integrations Section]")
        case .externalSources: String(localized: "External sources [Integrations Section]")
        case .extensionConfiguration: String(localized: "Extension settings [Integrations Section]")
        case .informationAccess: String(localized: "Information access [Integrations Section]")
        case .lifecycle: String(localized: "Extension management [Integrations Section]")
        case .unknown: nil
        }
    }

    static func sectionSymbol(_ kind: IntegrationSectionKind) -> String {
        switch kind {
        case .connection: Theme.Icon.connectors
        case .conversationAndPush: Theme.Icon.channels
        case .inboxAndSync, .externalSources: Theme.Icon.subscriptions
        case .extensionConfiguration: Theme.Icon.options
        case .informationAccess: Theme.Icon.permissions
        case .lifecycle: Theme.Icon.plugins
        case .unknown: Theme.Icon.integrations
        }
    }

    static func configurationGroupTitle(_ group: IntegrationConfigurationGroup) -> String? {
        switch group {
        case .connection: String(localized: "Connection [Integrations Config Group]")
        case .channel: String(localized: "Channel [Integrations Config Group]")
        case .inbox: String(localized: "Inbox [Integrations Config Group]")
        case .advanced: String(localized: "Advanced")
        case .general: String(localized: "General [Integrations Config Group]")
        case .unknown: nil
        }
    }

    static func failureMessage(_ failure: IntegrationFailure) -> String {
        switch failure {
        case .unknownManager:
            String(localized: "This assistant wasn't found on the hub. [Integrations Error]")
        case .offline:
            String(localized: "This assistant is offline. Reconnect it and try again. [Integrations Error]")
        case .scopeMismatch:
            String(localized: "The response didn't match the selected assistant. [Integrations Error]")
        case .unsupportedResource:
            String(localized: "This integration doesn't support editing here. [Integrations Error]")
        case .invalidHubURL:
            String(localized: "The hub address isn't valid. [Integrations Error]")
        case .invalidDraft:
            String(localized: "Your changes couldn't be encoded. Review the form and try again. [Integrations Error]")
        case .invalidResponse:
            String(localized: "The hub returned an unexpected response. [Integrations Error]")
        case .transport:
            String(localized: "Couldn't reach the hub. Check your connection and try again. [Integrations Error]")
        case .http(let status, _, let message):
            if let message, !message.isEmpty {
                message
            } else {
                String(localized: "The hub refused this request (HTTP \(status)). [Integrations Error]")
            }
        }
    }

    static func legacyDomainTitle(_ domain: LegacyIntegrationDomain) -> String {
        switch domain {
        case .channels: String(localized: "Channels")
        case .connectors: String(localized: "Connectors")
        case .subscriptions: String(localized: "Inbox Sources")
        case .extensions: String(localized: "Extensions")
        }
    }

    static func legacyDomainSymbol(_ domain: LegacyIntegrationDomain) -> String {
        switch domain {
        case .channels: Theme.Icon.channels
        case .connectors: Theme.Icon.connectors
        case .subscriptions: Theme.Icon.subscriptions
        case .extensions: Theme.Icon.plugins
        }
    }

    static func legacyDomainPage(_ domain: LegacyIntegrationDomain) -> SettingsPage {
        switch domain {
        case .channels: .channels
        case .connectors: .connectors
        case .subscriptions: .inboxSources
        case .extensions: .plugins
        }
    }

    /// Maps a section or legacy item reference to its owning legacy SettingsPage for non-editor flows
    /// (sign-in, binding, external sources, lifecycle, info access).
    static func owningPage(for ref: IntegrationRef, sectionKind: IntegrationSectionKind? = nil, manager: String?) -> SettingsPage? {
        switch ref.kind {
        case .extension:
            return .plugin(ref.id.rawValue, manager: manager)
        case .channel:
            return .channel(ref.id.rawValue, manager: manager)
        case .connector:
            switch ref.id.rawValue {
            case "mail": return .mail(manager: manager)
            case "feishu", "lark": return .feishu(manager: manager)
            default: return .connector(ref.id.rawValue, manager: manager)
            }
        case .service:
            switch ref.id.rawValue {
            case "mail": return .mail(manager: manager)
            case "feishu-bot": return .feishuBot
            case "lark": return .feishu(manager: manager)
            default: return nil
            }
        case .pushSource, .subscription:
            if sectionKind == .inboxAndSync { return .inboxSources }
            return .subscriptions(state: nil, manager: manager)
        case .unknown:
            return nil
        }
    }

    static func legacyRowName(_ row: LegacyIntegrationRow) -> String {
        if let name = row.fields["name"]?.string?.trimmingCharacters(in: .whitespacesAndNewlines), !name.isEmpty {
            return name
        }
        if let title = row.fields["title"]?.string?.trimmingCharacters(in: .whitespacesAndNewlines), !title.isEmpty {
            return title
        }
        return row.id.rawValue
    }

    static func legacyRowDestination(_ domain: LegacyIntegrationDomain, row: LegacyIntegrationRow, manager: String?) -> SettingsPage {
        switch domain {
        case .extensions: .plugin(row.id.rawValue, manager: manager)
        case .channels: .channel(row.id.rawValue, manager: manager)
        case .connectors:
            switch row.id.rawValue {
            case "mail": .mail(manager: manager)
            case "feishu", "lark": .feishu(manager: manager)
            default: .connector(row.id.rawValue, manager: manager)
            }
        case .subscriptions: .inboxSources
        }
    }
}

// MARK: - Channel routing editor pure helpers

nonisolated struct ChannelFeatureRowState: Identifiable, Equatable, Sendable {
    var id: String
    var title: String
    var description: String?
    var enabled: Bool
}

nonisolated enum ChannelTargetKindSelection: Equatable, Sendable {
    case main
    case new
    case conversation(machineID: String, sessionID: String, title: String?)
    case agent(title: String?)

    var tag: String {
        switch self {
        case .main: "main"
        case .new: "new"
        case .conversation(let machineID, let sessionID, _): "c:\(machineID)/\(sessionID)"
        case .agent: "agent"
        }
    }

    var destination: ChannelDestination? {
        switch self {
        case .main: .main
        case .new: .new
        case .conversation(let machineID, let sessionID, _): .conversation(machineID: machineID, sessionID: sessionID)
        case .agent: nil
        }
    }

    static func fromTag(_ tag: String) -> ChannelDestination? {
        switch tag {
        case "main": return .main
        case "new": return .new
        default:
            guard tag.hasPrefix("c:") else { return nil }
            let rest = tag.dropFirst(2)
            guard let slash = rest.firstIndex(of: "/") else { return nil }
            let machine = String(rest[..<slash])
            let session = String(rest[rest.index(after: slash)...])
            guard !machine.isEmpty, !session.isEmpty else { return nil }
            return .conversation(machineID: machine, sessionID: session)
        }
    }
}

/// Decoded snapshot of a channel's saved routing settings, separate from any unsaved draft patch.
nonisolated struct ChannelSettingsSnapshot: Equatable, Sendable {
    var name: String
    var enabled: Bool
    var savedTarget: ChannelTargetKindSelection
    var targetOverrideMode: String?
    var threadMode: ChannelThreadMode?
    var supportsThreadMode: Bool
    var threadIdleHours: Int?
    var supportsThreadIdleHours: Bool
    var features: [ChannelFeatureRowState]

    init(settings: IntegrationSettings) {
        let fields = settings.fields
        name = fields["name"]?.string?.isEmpty == false ? fields["name"]!.string! : settings.ref.id.rawValue
        enabled = fields["enabled"]?.bool ?? true
        if let targetObj = fields["target"]?.object {
            let kind = targetObj["kind"]?.string ?? "main"
            switch kind {
            case "new": savedTarget = .new
            case "conversation":
                savedTarget = .conversation(
                    machineID: targetObj["machine_id"]?.string ?? "",
                    sessionID: targetObj["session_id"]?.string ?? "",
                    title: targetObj["title"]?.string
                )
            case "agent": savedTarget = .agent(title: targetObj["title"]?.string)
            default: savedTarget = .main
            }
        } else {
            savedTarget = .main
        }
        targetOverrideMode = fields["target_override"]?["mode"]?.string
        if let rawThreadMode = fields["thread_mode"]?.string, !rawThreadMode.isEmpty {
            supportsThreadMode = true
            threadMode = ChannelThreadMode(rawValue: rawThreadMode)
        } else {
            supportsThreadMode = false
            threadMode = nil
        }
        // The server advertises both routing settings with `thread_mode` and omits a zero (default) `thread_idle_hours`.
        let rawIdleHours: Int? = if let hours = fields["thread_idle_hours"]?.int {
            max(0, hours)
        } else if let hoursDouble = fields["thread_idle_hours"]?.double, hoursDouble.isFinite {
            max(0, Int(hoursDouble))
        } else {
            nil
        }
        supportsThreadIdleHours = supportsThreadMode || rawIdleHours != nil
        threadIdleHours = supportsThreadIdleHours ? (rawIdleHours ?? 0) : nil
        var parsedFeatures: [ChannelFeatureRowState] = []
        if let array = fields["features"]?.array {
            var seen = Set<String>()
            for item in array {
                guard let obj = item.object, let id = obj["id"]?.string, !id.isEmpty,
                      seen.insert(id).inserted else { continue }
                let title = obj["title"]?.string?.isEmpty == false ? obj["title"]!.string! : id
                let on = obj["on"]?.bool ?? false
                parsedFeatures.append(.init(id: id, title: title, description: obj["description"]?.string, enabled: on))
            }
        } else if let map = fields["features"]?.object {
            for key in map.keys.sorted() {
                if case .bool(let on) = map[key] {
                    parsedFeatures.append(.init(id: key, title: key, description: nil, enabled: on))
                }
            }
        }
        features = parsedFeatures
    }

    /// Bounds `thread_idle_hours` to match the server's `MaxThreadIdleHours` (10 years).
    static let maxThreadIdleHours = 3650 * 24

    /// Idle timeout only applies when messages route outside the channel's default destination (aligned with Web).
    func showsThreadIdleHours(for effectiveMode: ChannelThreadMode) -> Bool {
        guard supportsThreadIdleHours else { return false }
        return !supportsThreadMode || effectiveMode != .channelDefault
    }

    static func targetOverrideDescription(_ mode: String) -> String {
        switch mode {
        case "groups_and_topics":
            String(localized: "Active routing override: messages are grouped by chat and topic instead of the saved default destination. [Integrations Channel]")
        case "chats_and_topics":
            String(localized: "Active routing override: each group, direct chat, and topic uses its own conversation instead of the saved default destination. [Integrations Channel]")
        case "topics":
            String(localized: "Active routing override: messages follow each topic thread instead of the saved default destination. [Integrations Channel]")
        case "threads":
            String(localized: "Active routing override: messages follow each thread instead of the saved default destination. [Integrations Channel]")
        default:
            String(localized: "Active routing override: this channel currently overrides the saved default destination. [Integrations Channel]")
        }
    }

    static func threadModeTitle(_ mode: ChannelThreadMode) -> String {
        switch mode {
        case .channelDefault: String(localized: "Channel default [Integrations Channel]")
        case .perGroupAndTopic: String(localized: "Per group & topic [Integrations Channel]")
        case .perTopic: String(localized: "Per topic [Integrations Channel]")
        case .perChatAndTopic: String(localized: "Per chat & topic [Integrations Channel]")
        case .unknown: String(localized: "Custom routing mode [Integrations Channel]")
        }
    }

    static func threadModeDescription(_ mode: ChannelThreadMode) -> String {
        switch mode {
        case .channelDefault:
            String(localized: "All messages follow the saved default destination above. [Integrations Channel]")
        case .perGroupAndTopic:
            String(localized: "Each topic gets its own chat, regular groups share one chat per group, and direct messages use the default destination. [Integrations Channel]")
        case .perTopic:
            String(localized: "Each topic gets its own chat; regular groups and direct messages follow the default destination. [Integrations Channel]")
        case .perChatAndTopic:
            String(localized: "Each group and each direct message shares one chat, and each topic gets its own. For channels that act as you in other people's chats. [Integrations Channel]")
        case .unknown:
            String(localized: "Configured on a newer assistant version. Choose a mode above to change it. [Integrations Channel]")
        }
    }

    /// Merges a local channel routing patch onto a refreshed server snapshot for conflict resolution.
    static func mergeDraft(_ localDraft: ChannelRoutingEdit, onto latest: IntegrationSettings) -> ChannelRoutingEdit {
        let latestSnapshot = ChannelSettingsSnapshot(settings: latest)
        var merged = localDraft
        if merged.enabled == latestSnapshot.enabled { merged.enabled = nil }
        if let target = merged.target, target == latestSnapshot.savedTarget.destination { merged.target = nil }
        if merged.threadMode == latestSnapshot.threadMode { merged.threadMode = nil }
        if merged.threadIdleHours == latestSnapshot.threadIdleHours { merged.threadIdleHours = nil }
        if let localFeatures = merged.features {
            let latestMap = Dictionary(latestSnapshot.features.map { ($0.id, $0.enabled) }, uniquingKeysWith: { first, _ in first })
            let kept = localFeatures.filter { latestMap[$0.key] != $0.value }
            merged.features = kept.isEmpty ? nil : kept
        }
        // Keep the user's explicit local edits even if a field now matches latest, when nothing else remains,
        // so resolving via `.merge` never yields a completely empty patch unexpectedly.
        if merged == ChannelRoutingEdit() { return localDraft }
        return merged
    }
}

// MARK: - Extension configuration editor pure helpers

/// Pure helpers for full extension configuration editing and 3-way conflict merging.
/// Always preserves the full configuration dictionary including fields outside visible groups.
nonisolated enum ExtensionConfigMerge {
    /// Decodes the extension's `form.fields` schema from `IntegrationSettings.fields`, returning `[]` when absent.
    static func decodeFormFields(from settings: IntegrationSettings) -> [ExtensionField] {
        guard let formFields = settings.fields["form"]?["fields"],
              let data = try? JSON.encoder.encode(formFields),
              let decoded = try? JSON.decoder.decode([ExtensionField].self, from: data) else {
            return []
        }
        return decoded
    }

    static func value(in config: [String: JSONValue], at path: [String]) -> JSONValue? {
        guard let first = path.first else { return nil }
        var current: JSONValue = .object(config)
        for segment in path {
            guard case .object(let dict) = current, let next = dict[segment] else { return nil }
            current = next
        }
        _ = first
        return current
    }

    /// Returns a full copy of `config` with `value` written (or removed when `nil`) at `path`.
    static func setting(
        _ config: [String: JSONValue],
        at path: [String],
        to value: JSONValue?
    ) -> [String: JSONValue] {
        guard let head = path.first else { return config }
        var copy = config
        if path.count == 1 {
            if let value {
                copy[head] = value
            } else {
                copy.removeValue(forKey: head)
            }
            return copy
        }
        let child = copy[head]?.object ?? [:]
        let updated = setting(child, at: Array(path.dropFirst()), to: value)
        if updated.isEmpty {
            copy.removeValue(forKey: head)
        } else {
            copy[head] = .object(updated)
        }
        return copy
    }

    /// 3-way merge for 409 `settings_moved` conflict recovery:
    /// Starts from `latestBase` (preserving remote edits on untouched keys), then replays every key
    /// added, changed or removed between `originalBase` and `localDraft`.
    static func threeWayMerge(
        originalBase: [String: JSONValue],
        localDraft: [String: JSONValue],
        latestBase: [String: JSONValue]
    ) -> [String: JSONValue] {
        var result = latestBase
        let allKeys = Set(originalBase.keys).union(localDraft.keys)
        for key in allKeys {
            let origVal = originalBase[key]
            let draftVal = localDraft[key]
            guard origVal != draftVal else { continue }
            if case .object(let origObj)? = origVal,
               case .object(let draftObj)? = draftVal,
               case .object(let latestObj)? = latestBase[key] {
                let mergedChild = threeWayMerge(originalBase: origObj, localDraft: draftObj, latestBase: latestObj)
                result[key] = .object(mergedChild)
            } else if let draftVal {
                result[key] = draftVal
            } else {
                result.removeValue(forKey: key)
            }
        }
        return result
    }

    /// Keys changed remotely between `originalBase` and `latestBase`, for concise conflict review.
    static func remoteChangedKeys(
        originalBase: [String: JSONValue],
        latestBase: [String: JSONValue]
    ) -> [String] {
        let keys = Set(originalBase.keys).union(latestBase.keys)
        return keys.filter { originalBase[$0] != latestBase[$0] }.sorted()
    }
}
#endif
