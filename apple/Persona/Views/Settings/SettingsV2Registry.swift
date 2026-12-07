#if os(iOS)
import Foundation

/// The SwiftUI Settings shell can group and search the existing native destinations without owning their settings.
enum SettingsV2Registry {
    enum Group: String, CaseIterable, Identifiable {
        case preferences, intelligence, capabilities, system

        var id: String { rawValue }

        var title: String {
            switch self {
            case .preferences: String(localized: "Preferences [Settings V2]")
            case .intelligence: String(localized: "Intelligence [Settings V2]")
            case .capabilities: String(localized: "Capabilities [Settings V2]")
            case .system: String(localized: "System")
            }
        }

        var assistantScoped: Bool { self == .intelligence || self == .capabilities }
    }

    enum Category: String, CaseIterable, Identifiable, Hashable {
        case general, appearance, notifications
        case assistant, memory, knowledge, automation, safety
        case models, agents, integrations
        case modules, devices, hub, labs

        var id: String { rawValue }

        var group: Group {
            switch self {
            case .general, .appearance, .notifications: .preferences
            case .assistant, .memory, .knowledge, .automation, .safety: .intelligence
            case .models, .agents, .integrations: .capabilities
            case .modules, .devices, .hub, .labs: .system
            }
        }

        var assistantScoped: Bool { group.assistantScoped }

        var title: String {
            switch self {
            case .general: String(localized: "General [Settings V2]")
            case .appearance: String(localized: "Appearance")
            case .notifications: String(localized: "Notifications")
            case .assistant: String(localized: "Assistant")
            case .memory: String(localized: "Memory [Assistant Profile View 7a6335]")
            case .knowledge: String(localized: "Knowledge")
            case .automation: String(localized: "Automation [Settings V2]")
            case .safety: String(localized: "Safety [Settings V2]")
            case .models: String(localized: "Models")
            case .agents: String(localized: "Agents")
            case .integrations: String(localized: "Integrations [Settings Entry]")
            case .modules: String(localized: "Modules [Settings V2]")
            case .devices: String(localized: "Devices & Pairing")
            case .hub: String(localized: "Hub")
            case .labs: String(localized: "Labs [Settings Entry]")
            }
        }

        var symbol: String {
            switch self {
            case .general: Theme.Icon.settings
            case .appearance: Theme.Icon.style
            case .notifications: Theme.Icon.notifications
            case .assistant: Theme.Icon.ai
            case .memory: Theme.Icon.memory
            case .knowledge: Theme.Icon.knowledge
            case .automation: Theme.Icon.schedule
            case .safety: Theme.Icon.permissions
            case .models: Theme.Icon.model
            case .agents: Theme.Icon.agents
            case .integrations: Theme.Icon.integrations
            case .modules: Theme.Icon.options
            case .devices: Theme.Icon.credentials
            case .hub: Theme.Icon.server
            case .labs: Theme.Icon.labs
            }
        }

        /// Use the route to classify entries. Registered modules share the Modules category regardless of their IDs.
        fileprivate init?(page: SettingsPage) {
            switch page {
            case .language, .messages, .translation, .storage, .about: self = .general
            case .appearance, .themeColor, .style, .colorScheme, .layout, .sidebarPages: self = .appearance
            case .notifications: self = .notifications
            case .assistant, .persona, .managers: self = .assistant
            case .assistantProfile(.memory), .assistantProfile(.prompts): self = .memory
            case .knowledgeSelection: self = .knowledge
            case .assistantProfile(.routines), .triage, .agentFollowUp: self = .automation
            case .standingAuthorizations, .sent, .defaultPermissions: self = .safety
            case .models, .modelConfiguration: self = .models
            case .agents, .templates, .claude, .codex, .agy: self = .agents
            case .integrations, .channels, .connectors, .inboxSources, .plugins: self = .integrations
            case .meetings, .health, .alarms, .module, .assistantProfile(.replySpeech): self = .modules
            case .pairing, .phoneData, .computers: self = .devices
            case .hubs, .hub, .publishedPages: self = .hub
            case .labs: self = .labs
            default: return nil
            }
        }
    }

    struct SearchResult: Identifiable {
        let category: Category
        let entry: SettingsEntry
        var id: String { entry.id }
    }

    struct SearchResults {
        let categories: [Category]
        let entries: [SearchResult]
    }

    /// The shell supplies the device choices it already observes.
    struct DevicePreferences {
        var language: AppLanguage = .system
        var style: AppStyle = .glass
        var color: ThemeColor = .style
        var colorScheme: ColorSchemeChoice = .system
        var textSize: TextSize = .standard
        var translationEnabled = false
    }

    struct GroupSection: Identifiable, Equatable {
        let group: Group
        let categories: [Category]
        var id: Group { group }
    }

    enum HubBadge: Equatable {
        case update(String)
        case disconnected(String)
        case connected(String)

        var text: String {
            switch self {
            case .update(let text), .disconnected(let text), .connected(let text): text
            }
        }

        static func resolve(update: HubUpdateStatus?, looksConnected: Bool, connectionLabel: String) -> HubBadge {
            let updateText = SettingsHubVersion.update(update)
            if !updateText.isEmpty { return .update(updateText) }
            if !looksConnected { return .disconnected(connectionLabel) }
            let version = update?.version ?? ""
            return .connected(version.isEmpty ? String(localized: "Connected [Settings V2]") : version)
        }

        @MainActor static func status(for model: AppModel) -> HubBadge {
            resolve(update: model.hubUpdate, looksConnected: model.live.looksConnected, connectionLabel: SettingsHubLink.state(model))
        }
    }

    static let groups = Group.allCases

    static func isEnabled(state: APIClient.AssistantState?) -> Bool { state?.settingsV2 == true }

    static func categories(in group: Group, for model: AppModel) -> [Category] {
        let visible = Set(visibleEntries(for: model).map(\.category))
        return Category.allCases.filter { $0.group == group && visible.contains($0) }
    }

    static func sections(for model: AppModel, modifiedOnly: Bool = false, modified: Set<Category> = []) -> [GroupSection] {
        let visible = Set(visibleEntries(for: model).map(\.category))
        return groups.compactMap { group in
            let categories = Category.allCases.filter { category in
                category.group == group && visible.contains(category) && (!modifiedOnly || modified.contains(category))
            }
            return categories.isEmpty ? nil : GroupSection(group: group, categories: categories)
        }
    }

    static func entries(in category: Category, for model: AppModel) -> [SettingsEntry] {
        visibleEntries(for: model).filter { $0.category == category }.map(\.entry)
    }

    /// Single-entry categories open their native page directly; multi-entry categories open a focused category list.
    static func destination(for category: Category, model: AppModel) -> SettingsPage {
        let visible = entries(in: category, for: model)
        if visible.count == 1, let only = visible.first {
            return only.page
        }
        return .v2Category(category)
    }

    static func search(_ query: String, for model: AppModel) -> SearchResults {
        let words = query.split(whereSeparator: \.isWhitespace)
        guard !words.isEmpty else { return SearchResults(categories: [], entries: []) }
        let results = visibleEntries(for: model)
        let visible = Set(results.map(\.category))
        let categories = Category.allCases.filter { category in
            let text = category.title + " " + category.rawValue
            return visible.contains(category) && words.allSatisfy { text.localizedStandardContains(String($0)) }
        }
        return SearchResults(categories: categories, entries: results.filter { $0.entry.matches(query) })
    }

    /// Marks categories with known non-default values. Missing profile fields carry no evidence of a change.
    static func modifiedCategories(state: APIClient.AssistantState?, device: DevicePreferences = .init()) -> Set<Category> {
        var modified: Set<Category> = []
        if device.language != .system || device.translationEnabled { modified.insert(.general) }
        if device.style != .glass || device.color != .style || device.colorScheme != .system || device.textSize != .standard {
            modified.insert(.appearance)
        }
        guard let state else { return modified }
        if state.notes?.isEmpty == false || state.mainTasksQuiet == false || state.ownerReplyApproval == true {
            modified.insert(.assistant)
        }
        if state.memoryDreaming == true { modified.insert(.memory) }
        if state.kbTopics == false { modified.insert(.knowledge) }
        if state.startRequestedTasks == false || state.mainSupervisesOwnTasks == true || state.agentTasks == true ||
            state.orchestrationPolicy == "model_led" {
            modified.insert(.automation)
        }
        if let mode = state.defaultPermissionMode, !mode.isEmpty, mode != "default" { modified.insert(.safety) }
        if let attendance = state.meetingAttendanceDefault, !attendance.isEmpty, attendance != "off" {
            modified.insert(.modules)
        }
        if state.settingsV2 == true || state.agentsHighlights == true { modified.insert(.labs) }
        return modified
    }

    private static func visibleEntries(for model: AppModel) -> [SearchResult] {
        (SettingsCatalog.entries + directEntries).compactMap { entry in
            guard entry.shows(in: model), let category = Category(page: entry.page) else { return nil }
            return SearchResult(category: category, entry: entry)
        }
    }

    /// Native subpages that v2 links directly. The legacy home and its search keep their existing catalog.
    private static let directEntries: [SettingsEntry] = [
        .init(id: "memory", title: String(localized: "Memory [Assistant Profile View 7a6335]"), symbol: Theme.Icon.memory,
              group: .assistant, page: .assistantProfile(.memory), aliases: ""),
        .init(id: "saved-prompts", title: String(localized: "Saved Prompts"), symbol: Theme.Icon.quickCommands,
              group: .assistant, page: .assistantProfile(.prompts), aliases: ""),
        .init(id: "routines", title: String(localized: "Scheduled Tasks"), symbol: Theme.Icon.schedule,
              group: .assistant, page: .assistantProfile(.routines), aliases: String(localized: "Routines"), shown: .scheduledTasks),
        .init(id: "sent", title: String(localized: "Records sent as you"), symbol: Theme.Icon.sentAsYou,
              group: .assistant, page: .sent, aliases: "", shown: .pairedHub),
        .init(id: "default-permissions", title: String(localized: "Default Permissions"), symbol: Theme.Icon.permissions,
              group: .assistant, page: .defaultPermissions, aliases: "", shown: .pairedHub),
        .init(id: "model-configuration", title: String(localized: "Model Settings [Launcher Model Picker 8cbcf7]"), symbol: Theme.Icon.model,
              group: .assistant, page: .modelConfiguration, aliases: ""),
        .init(id: "reply-speech", title: String(localized: "Read Replies Aloud"), symbol: Theme.Icon.answersAloud,
              group: .assistant, page: .assistantProfile(.replySpeech), aliases: "", shown: .phone)
    ]
}
#endif
