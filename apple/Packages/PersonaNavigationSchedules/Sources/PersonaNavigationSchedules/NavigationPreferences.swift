import Foundation
import PersonaWire

public enum NavigationSidebarVisibility {
    public static let v1Feature = "navigation_sidebar_visibility_v1"
    public static let v2Feature = "navigation_sidebar_visibility_v2"

    /// Canonicalizes cross-client sidebar page key aliases (`knowledge` -> `kb`, `schedules` -> `routines`,
    /// `token_usage` -> `machines`, `extension:<ext>/<id>` -> `p:<ext>/<id>`). Returns nil for empty input.
    public static func canonicalPageKey(_ raw: String) -> String? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        if trimmed.hasPrefix("extension:") {
            let rest = trimmed.dropFirst("extension:".count)
            guard !rest.isEmpty, rest.contains("/") else { return nil }
            return "p:\(rest)"
        }
        return switch trimmed {
        case "knowledge": "kb"
        case "schedules": "routines"
        case "token_usage": "machines"
        default: trimmed
        }
    }

    public static func canonicalPageID(_ raw: String) -> NavigationPageID? {
        canonicalPageKey(raw).map(NavigationPageID.init(rawValue:))
    }

    public static func canonicalPageID(_ id: NavigationPageID) -> NavigationPageID? {
        canonicalPageID(id.rawValue)
    }

    public static func isExtensionPage(_ key: String) -> Bool {
        key.hasPrefix("p:")
    }

    public static func isExtensionPage(_ id: NavigationPageID) -> Bool {
        isExtensionPage(id.rawValue)
    }

    /// Built-in (non-extension) sidebar pages (including `settings`).
    public static func isBuiltInPage(_ key: String) -> Bool {
        !isExtensionPage(key)
    }

    public static func isBuiltInPage(_ id: NavigationPageID) -> Bool {
        isBuiltInPage(id.rawValue)
    }

    /// Evaluates whether a page key is visible in the sidebar / More list under the v2 default-hidden contract:
    /// - Omitted keys (`sidebar_omitted`) are always hidden.
    /// - All sidebar pages — built-in (including `settings`) and extension (`p:`) — are visible only when explicitly
    ///   present in `enabled`.
    public static func isPageVisible(
        _ key: String,
        enabled: Set<NavigationPageID>,
        omitted: Set<NavigationPageID>
    ) -> Bool {
        guard let id = canonicalPageID(key) else { return false }
        return isPageVisible(id, enabled: enabled, omitted: omitted)
    }

    public static func isPageVisible(
        _ id: NavigationPageID,
        enabled: Set<NavigationPageID>,
        omitted: Set<NavigationPageID>
    ) -> Bool {
        let canonical = canonicalPageID(id) ?? id
        if omitted.contains(canonical) { return false }
        return enabled.contains(canonical)
    }

    /// Normalizes and deduplicates a list of sidebar page keys while preserving order.
    public static func normalizeKeys(_ keys: [String]) -> [NavigationPageID] {
        var seen = Set<NavigationPageID>()
        return keys.compactMap { key in
            guard let id = canonicalPageID(key) else { return nil }
            return seen.insert(id).inserted ? id : nil
        }
    }

    /// Projects a catalog against a navigation record's `pages`, `sidebar_enabled`, and `sidebar_omitted`
    /// following `spec/fixtures/navigation/sidebar-default-hidden.json` and `spec/fixtures/ui-placements/behavior.json`.
    /// Opted-in grouped extension pages default into `shown` up to the 3-page extension cap; ungrouped extension
    /// pages (and grouped extensions past the cap) default into `more` unless listed in `pages.shown`.
    public static func projectCatalog(
        _ catalog: [NavigationPageID],
        record: NavigationPreferences,
        groupedPages: Set<NavigationPageID> = []
    ) -> (shown: [NavigationPageID], more: [NavigationPageID], visibleKeys: [NavigationPageID]) {
        let arrangement = record.pages ?? NavigationArrangement()
        let omitted = Set(record.sidebarOmitted ?? [])
        let enabled = Set(record.sidebarEnabled ?? [])
        let ordered = arrangement.orderedPages(catalog)
        let shownSet = Set(arrangement.shown.compactMap(canonicalPageID))
        let hiddenSet = Set(arrangement.hidden.compactMap(canonicalPageID))
        let groupedSet = Set(groupedPages.compactMap(canonicalPageID))
        var shown: [NavigationPageID] = []
        var more: [NavigationPageID] = []
        var extensionShownCount = 0
        let extensionCap = 3
        for id in ordered {
            guard isPageVisible(id, enabled: enabled, omitted: omitted) else { continue }
            let canonical = canonicalPageID(id) ?? id
            if hiddenSet.contains(canonical) {
                more.append(id)
            } else if shownSet.contains(canonical) {
                shown.append(id)
                if isExtensionPage(canonical) { extensionShownCount += 1 }
            } else if isExtensionPage(canonical), groupedSet.contains(canonical), extensionShownCount < extensionCap {
                shown.append(id)
                extensionShownCount += 1
            } else {
                more.append(id)
            }
        }
        return (shown: shown, more: more, visibleKeys: shown + more)
    }
}

/// The whole navigation document. Edits sent to the hub still patch only the field that changed.
public struct NavigationPreferences: Codable, Sendable {
    public var pages: NavigationArrangement?
    public let sidebarOmitted: [NavigationPageID]?
    public let sidebarEnabled: [NavigationPageID]?
    let isVisibilityOnly: Bool
    private let extra: [String: JSONValue]

    private enum CodingKeys: String, CodingKey {
        case pages
        case sidebarOmitted = "sidebar_omitted"
        case sidebarEnabled = "sidebar_enabled"
    }

    public init(
        pages: NavigationArrangement? = nil,
        sidebarOmitted: [NavigationPageID]? = nil,
        sidebarEnabled: [NavigationPageID]? = nil
    ) {
        self.pages = pages
        self.sidebarOmitted = sidebarOmitted.map { NavigationSidebarVisibility.normalizeKeys($0.map(\.rawValue)) }
        self.sidebarEnabled = sidebarEnabled.map { NavigationSidebarVisibility.normalizeKeys($0.map(\.rawValue)) }
        self.isVisibilityOnly = false
        self.extra = [:]
    }

    public init(from decoder: any Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        pages = try fields.decodeIfPresent(NavigationArrangement.self, forKey: .pages)
        if pages != nil {
            let pageFields = try fields.nestedContainer(keyedBy: NavigationArrangement.CodingKeys.self, forKey: .pages)
            isVisibilityOnly = pageFields.contains(.hidden) && pageFields.allKeys.count == 1
        } else {
            isVisibilityOnly = false
        }
        sidebarOmitted = try fields.decodeIfPresent([String].self, forKey: .sidebarOmitted)
            .map(NavigationSidebarVisibility.normalizeKeys)
        sidebarEnabled = try fields.decodeIfPresent([String].self, forKey: .sidebarEnabled)
            .map(NavigationSidebarVisibility.normalizeKeys)
        extra = try decoder.otherFields(excluding: CodingKeys.self)
    }

    public func encode(to encoder: any Encoder) throws {
        try extra.encode(to: encoder)
        var fields = encoder.container(keyedBy: CodingKeys.self)
        try fields.encodeIfPresent(pages, forKey: .pages)
        try fields.encodeIfPresent(sidebarOmitted, forKey: .sidebarOmitted)
        try fields.encodeIfPresent(sidebarEnabled, forKey: .sidebarEnabled)
    }
}

private struct Field: CodingKey {
    let stringValue: String
    var intValue: Int? { nil }
    init(stringValue: String) { self.stringValue = stringValue }
    init?(intValue: Int) { nil }
}

extension Decoder {
    /// Retain fields owned by newer clients without decoding the known values a second time.
    func otherFields<Key: CodingKey>(excluding: Key.Type) throws -> [String: JSONValue] {
        let fields = try container(keyedBy: Field.self)
        var extra: [String: JSONValue] = [:]
        for key in fields.allKeys where Key(stringValue: key.stringValue) == nil {
            extra[key.stringValue] = try fields.decode(JSONValue.self, forKey: key)
        }
        return extra
    }
}
