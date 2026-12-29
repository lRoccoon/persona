import Foundation
import Observation
import PersonaWire

// The personal-agents list prefs shared with the web (docs/protocol/protocol.md 「Personal Agent list preferences」): pins, the view
// (Group By / Sort / Display / Source), and custom sections. Kept on the hub (GET/PUT /api/v1/agents/prefs), cached in
// UserDefaults; an older hub without the endpoint leaves them local.

nonisolated enum AgentGroupBy: String, Codable, CaseIterable, Sendable {
    case date, provider, none
    var label: String { switch self { case .date: String(localized: "Date"); case .provider: String(localized: "Source"); case .none: String(localized: "None [Personal Agent Prefs fcd40e]") } }
}

nonisolated enum AgentSortBy: String, Codable, CaseIterable, Sendable {
    case updated, unread, name
    var label: String { switch self { case .updated: String(localized: "Recently Updated"); case .unread: String(localized: "Unread Count"); case .name: String(localized: "Name [Personal Agent Prefs d44e9b]") } }
}

nonisolated enum AgentShow: String, Codable, CaseIterable, Sendable {
    case all, unread, sendable
    var label: String { switch self { case .all: String(localized: "All"); case .unread: String(localized: "Unread Only"); case .sendable: String(localized: "Sendable Only") } }
}

nonisolated struct PersonalAgentView: Codable, Hashable, Sendable {
    var group: String?
    var sort: String?
    var show: String?
    var providers: [String]?

    var groupBy: AgentGroupBy { group.flatMap(AgentGroupBy.init(rawValue:)) ?? .date }
    var sortBy: AgentSortBy { sort.flatMap(AgentSortBy.init(rawValue:)) ?? .updated }
    var showMode: AgentShow { show.flatMap(AgentShow.init(rawValue:)) ?? .all }
    var providerFilter: [String] { providers ?? [] }
    var isDefault: Bool { groupBy == .date && sortBy == .updated && showMode == .all && providerFilter.isEmpty }
}

nonisolated struct PersonalAgentSection: Codable, Hashable, Identifiable, Sendable {
    var id: String
    var name: String
}

nonisolated struct PersonalAgentPrefs: Codable, Hashable, Sendable {
    var pins: [String] = []
    var view = PersonalAgentView()
    var sections: [PersonalAgentSection] = []
    var assign: [String: String] = [:]
    /// Removed from the list: session id → when (ms). Changed only through hide / unhide; the hub keeps its own on a save.
    var hidden: [String: Int64]?

    init() {}
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        pins = try c.decodeIfPresent([String].self, forKey: .pins) ?? []
        view = try c.decodeIfPresent(PersonalAgentView.self, forKey: .view) ?? PersonalAgentView()
        sections = try c.decodeIfPresent([PersonalAgentSection].self, forKey: .sections) ?? []
        assign = try c.decodeIfPresent([String: String].self, forKey: .assign) ?? [:]
        hidden = try c.decodeIfPresent([String: Int64].self, forKey: .hidden)
    }
    enum CodingKeys: String, CodingKey { case pins, view, sections, assign, hidden }

    func isPinned(_ id: String) -> Bool { pins.contains(id) }
    mutating func togglePin(_ id: String) {
        if let i = pins.firstIndex(of: id) { pins.remove(at: i) } else { pins.insert(id, at: 0) }
    }
    mutating func assign(_ id: String, to section: String?) {
        if let section { assign[id] = section } else { assign[id] = nil }
    }
    mutating func addSection(_ name: String, id: String = "s" + String(Int(Date().timeIntervalSince1970 * 1000), radix: 36)) {
        let n = name.trimmingCharacters(in: .whitespacesAndNewlines)
        if !n.isEmpty { sections.append(PersonalAgentSection(id: id, name: n)) }
    }
    mutating func removeSection(_ id: String) {
        sections.removeAll { $0.id == id }
        assign = assign.filter { $0.value != id }
    }
    /// Reset to Default: the view only; pins and sections stay.
    mutating func resetView() { view = PersonalAgentView() }
    mutating func toggleProvider(_ p: String, all: [String]) {
        var cur = view.providerFilter.isEmpty ? all : view.providerFilter
        if let i = cur.firstIndex(of: p) { cur.remove(at: i) } else { cur.append(p) }
        view.providers = Set(cur) == Set(all) ? [] : cur
    }
}

nonisolated struct PersonalAgentGroup: Identifiable, Hashable, Sendable {
    var id: String // pinned, sec:<id>, p:<provider>, d:<bucket>, all
    var label: String
    var sessions: [PersonalAgentSession]
    var unread: Int { sessions.reduce(0) { $0 + $1.unreadCount } }
}

nonisolated enum PersonalAgentArrange {
    /// A provider's product name, the same on every client (the web's `PROVIDER_LABEL`); "Bot" for a computer's own bots
    /// and "Other" for none.
    static func providerLabel(_ p: String) -> String {
        if p == "bot" { return String(localized: "Bot") }
        return ["grok_bot": "Grok Bot", "muse": "Muse", "muse2api": "Muse", "cue": "Cue", "dots": "Dots", "claude_duet": "Claude Duet",
                "gemini_tasks": "Gemini", "gemini_app": "Gemini for Mac", "groq": "Groq"][p] ?? (p.isEmpty ? String(localized: "Other") : p)
    }

    /// The mark of a provider that is its product's own agent (the web's `PROVIDER_MARK`, #31778), nil for any other:
    /// Dots and Grok Bot are other products and keep their letters.
    static func providerBrand(_ p: String) -> String? {
        switch p {
        case "claude_duet": Theme.Brand.claude
        case "gemini_tasks", "gemini_app": Theme.Brand.gemini
        default: nil
        }
    }

    static func bucket(_ ms: Int64, now: Date, calendar: Calendar = .current) -> (key: String, label: String, order: Int) {
        let t = Date(timeIntervalSince1970: Double(ms) / 1000)
        let today = calendar.startOfDay(for: now)
        let day: TimeInterval = 86_400
        if t >= today { return ("today", String(localized: "Today"), 0) }
        if t >= today.addingTimeInterval(-day) { return ("yesterday", String(localized: "Yesterday"), 1) }
        if t >= today.addingTimeInterval(-7 * day) { return ("week", String(localized: "Last 7 Days"), 2) }
        if t >= today.addingTimeInterval(-30 * day) { return ("month", String(localized: "Last 30 Days"), 3) }
        return ("older", String(localized: "Earlier"), 4)
    }

    /// Same order as the web's arrangeSessions: filter, Pinned (pin order), custom sections, then the grouping.
    static func arrange(_ list: [PersonalAgentSession], prefs: PersonalAgentPrefs, query: String = "", now: Date = Date()) -> [PersonalAgentGroup] {
        let v = prefs.view
        let q = query.trimmingCharacters(in: .whitespaces)
        let keep = list.filter { s in
            (q.isEmpty || s.title.localizedCaseInsensitiveContains(q) || s.provider.localizedCaseInsensitiveContains(q)
                || providerLabel(s.provider).localizedCaseInsensitiveContains(q))
                && (v.showMode != .unread || s.unreadCount > 0) && (v.showMode != .sendable || s.canSend)
                && (v.providerFilter.isEmpty || v.providerFilter.contains(s.provider))
        }
        let byID = Dictionary(keep.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
        var out: [PersonalAgentGroup] = []
        let pinned = prefs.pins.compactMap { byID[$0] }
        var used = Set(pinned.map(\.id))
        if !pinned.isEmpty { out.append(PersonalAgentGroup(id: "pinned", label: String(localized: "Pinned [Personal Agent List View fb47db]"), sessions: pinned)) }
        let cmp: (PersonalAgentSession, PersonalAgentSession) -> Bool = { a, b in
            switch v.sortBy {
            case .unread: a.unreadCount != b.unreadCount ? a.unreadCount > b.unreadCount : a.rankTimeMs > b.rankTimeMs
            case .name: a.title != b.title ? a.title.localizedStandardCompare(b.title) == .orderedAscending : a.rankTimeMs > b.rankTimeMs
            case .updated: a.rankTimeMs > b.rankTimeMs
            }
        }
        for sec in prefs.sections {
            let ss = keep.filter { !used.contains($0.id) && prefs.assign[$0.id] == sec.id }.sorted(by: cmp)
            used.formUnion(ss.map(\.id))
            if !ss.isEmpty { out.append(PersonalAgentGroup(id: "sec:\(sec.id)", label: sec.name, sessions: ss)) }
        }
        let rest = keep.filter { !used.contains($0.id) }.sorted(by: cmp)
        switch v.groupBy {
        case .none:
            if !rest.isEmpty { out.append(PersonalAgentGroup(id: "all", label: out.isEmpty ? "" : String(localized: "Other"), sessions: rest)) }
        case .provider:
            var order: [String] = []
            var by: [String: [PersonalAgentSession]] = [:]
            for s in rest {
                if by[s.provider] == nil { order.append(s.provider) }
                by[s.provider, default: []].append(s)
            }
            var gs = order.map { PersonalAgentGroup(id: "p:\($0)", label: providerLabel($0), sessions: by[$0]!) }
            if v.sortBy == .name { gs.sort { $0.label.localizedStandardCompare($1.label) == .orderedAscending } }
            else { gs.sort { ($0.sessions.map(\.rankTimeMs).max() ?? 0) > ($1.sessions.map(\.rankTimeMs).max() ?? 0) } }
            out += gs
        case .date:
            var by: [String: (label: String, order: Int, ss: [PersonalAgentSession])] = [:]
            for s in rest {
                let b = bucket(s.rankTimeMs, now: now)
                by[b.key, default: (b.label, b.order, [])].ss.append(s)
            }
            out += by.sorted { $0.value.order < $1.value.order }.map { PersonalAgentGroup(id: "d:\($0.key)", label: $0.value.label, sessions: $0.value.ss) }
        }
        return out
    }
}

@MainActor @Observable
final class PersonalAgentPrefsStore {
    static let shared = PersonalAgentPrefsStore()

    private struct HubKey: Hashable {
        let config: ServerConfig
        let group: String
        init(_ api: APIClient) { config = api.config; group = api.group }
        var ownerKey: String { "\(config.url.absoluteString)\n\(group)" }
    }

    private static let cachedOwnerKey = "persona.personalAgentPrefs.owner"
    private static let cachedOwnerPref = PrefKey<String?>(cachedOwnerKey)
    private static let localPrefsByOwnerKey = "persona.personalAgentPrefs.localByOwner"
    private static let legacyMigrationKey = "persona.personalAgentPrefs.legacyMigration"
    private static let localPrefsByOwnerCacheName = "personal-agent-prefs-local-by-owner"
    private static let legacyMigrationCacheName = "personal-agent-prefs-legacy-migration"

    private(set) var prefs: PersonalAgentPrefs
    private let defaults: UserDefaults
    private var lastConfirmed: PersonalAgentPrefs
    private var hubBacked = true
    private var activeHub: HubKey?
    private var confirmedHub: HubKey?
    private var cachedOwner: String?
    private var hasUnownedCache = false
    /// Preserves pre-upgrade unowned cached preferences so a legacy 404/405 hub can migrate them without
    /// risking a full-snapshot PUT onto a modern hub.
    private var legacyMigrationCache: PersonalAgentPrefs?
    private var awaitingHubLoad = false
    private var hubGeneration: UInt64 = 0
    private var lastLoadError: String?
    /// Persists local-only preferences across hub switches and restarts for older hubs (404/405).
    private var localPrefsByOwner: [String: PersonalAgentPrefs] = [:]
    private var seq = 0
    private var readSeq: UInt64 = 0
    private var appliedReadSeq: UInt64 = 0
    private var activeLoadCount = 0
    private var pendingSavesByHub: [HubKey: Int] = [:]
    private var saveTaskByHub: [HubKey: Task<Void, Never>] = [:]

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        _ = NativeStateMigration.defaults(defaults)
        // Main cached prefs stay on NativeStateMigration's rolling-upgrade bridge (NativeStateMigrationTests).
        let saved = NativeStateMigration.readPrefs(PersonalAgentPrefs.self, defaults: defaults)
        let cached = saved ?? PersonalAgentPrefs()
        prefs = cached
        lastConfirmed = cached
        cachedOwner = defaults.pref(Self.cachedOwnerPref)
        hasUnownedCache = saved != nil && cachedOwner == nil
        if let decoded = StateCacheMigration.loadOrMigrate(
            cacheName: Self.legacyMigrationCacheName,
            as: PersonalAgentPrefs.self,
            legacyKeys: [Self.legacyMigrationKey],
            defaults: defaults,
            legacyDecoder: JSON.plainDecoder
        ) {
            legacyMigrationCache = decoded
        } else if hasUnownedCache, let saved {
            legacyMigrationCache = saved
            StateCacheMigration.save(
                saved,
                cacheName: Self.legacyMigrationCacheName,
                legacyKeys: [Self.legacyMigrationKey],
                defaults: defaults
            )
        }
        if let decoded = StateCacheMigration.loadOrMigrate(
            cacheName: Self.localPrefsByOwnerCacheName,
            as: [String: PersonalAgentPrefs].self,
            legacyKeys: [Self.localPrefsByOwnerKey],
            defaults: defaults,
            legacyDecoder: JSON.plainDecoder
        ) {
            localPrefsByOwner = decoded
        }
    }

    private func cache(_ p: PersonalAgentPrefs, owner: HubKey? = nil) {
        prefs = p
        if let d = try? JSON.plainEncoder.encode(p) { NativeStateMigration.writePrefs(d, defaults: defaults) }
        if let owner {
            let key = owner.ownerKey
            cachedOwner = key
            hasUnownedCache = false
            defaults.setPref(key, for: Self.cachedOwnerPref)
        }
    }

    private func persistLocalPrefs(_ p: PersonalAgentPrefs, for hub: HubKey) {
        localPrefsByOwner[hub.ownerKey] = p
        StateCacheMigration.save(
            localPrefsByOwner,
            cacheName: Self.localPrefsByOwnerCacheName,
            legacyKeys: [Self.localPrefsByOwnerKey],
            defaults: defaults
        )
    }

    func load(_ api: APIClient?) async {
        guard let api, !Task.isCancelled else { return }
        let hub = HubKey(api)
        let switchingFromCache = activeHub == nil && (hasUnownedCache || (cachedOwner != nil && cachedOwner != hub.ownerKey))
        if let previous = activeHub, previous != hub {
            if !hubBacked { persistLocalPrefs(prefs, for: previous) }
            hubGeneration &+= 1
            activeHub = hub
            confirmedHub = nil
            awaitingHubLoad = true
            lastLoadError = nil
            activeLoadCount = 0
            hubBacked = true
            appliedReadSeq = readSeq // fence out any in-flight read from the previous hub
            prefs = PersonalAgentPrefs()
            lastConfirmed = PersonalAgentPrefs()
        } else if switchingFromCache {
            hubGeneration &+= 1
            activeHub = hub
            confirmedHub = nil
            hasUnownedCache = false
            awaitingHubLoad = true
            lastLoadError = nil
            activeLoadCount = 0
            hubBacked = true
            appliedReadSeq = readSeq
            prefs = PersonalAgentPrefs()
            lastConfirmed = PersonalAgentPrefs()
        } else if activeHub == nil {
            activeHub = hub
            awaitingHubLoad = true
        }
        let gen = hubGeneration
        let mine = seq
        activeLoadCount += 1
        defer {
            if hubGeneration == gen, activeLoadCount > 0 { activeLoadCount -= 1 }
        }
        while (pendingSavesByHub[hub] ?? 0) > 0 {
            await saveTaskByHub[hub]?.value // wait for any in-flight save on the target hub before fetching
            guard !Task.isCancelled, activeHub == hub, hubGeneration == gen, mine == seq else { return }
        }
        readSeq &+= 1
        let readMine = readSeq
        do {
            let p = try await api.personalAgentPrefs()
            guard !Task.isCancelled, mine == seq,
                  (pendingSavesByHub[hub] ?? 0) == 0,
                  activeHub == hub, hubGeneration == gen,
                  readMine > appliedReadSeq else { return } // older, cancelled, or cross-hub reads must not overwrite newer state
            appliedReadSeq = readMine
            confirmedHub = hub
            awaitingHubLoad = false
            lastLoadError = nil
            lastConfirmed = p
            hubBacked = true
            cache(p, owner: hub)
        } catch let e as APIError where e.status == 404 || e.status == 405 {
            guard !Task.isCancelled, mine == seq,
                  (pendingSavesByHub[hub] ?? 0) == 0,
                  activeHub == hub, hubGeneration == gen,
                  readMine == readSeq else { return }
            appliedReadSeq = readMine
            confirmedHub = hub
            awaitingHubLoad = false
            lastLoadError = nil
            hubBacked = false
            if let local = localPrefsByOwner[hub.ownerKey] {
                lastConfirmed = local
                cache(local, owner: hub)
            } else if let migrated = legacyMigrationCache {
                legacyMigrationCache = nil
                defaults.removeObject(forKey: Self.legacyMigrationKey)
                persistLocalPrefs(migrated, for: hub)
                lastConfirmed = migrated
                cache(migrated, owner: hub)
            }
        } catch {
            if !Task.isCancelled, activeHub == hub, hubGeneration == gen, !error.isCancellation {
                lastLoadError = error.localizedDescription
            }
        }
    }

    func update(_ api: APIClient?, _ change: (inout PersonalAgentPrefs) -> Void, onFailure: @escaping (String) -> Void = { _ in }) {
        if let api {
            let hub = HubKey(api)
            let wrongActiveHub = activeHub != nil && activeHub != hub
            let unconfirmedSwitch = awaitingHubLoad || (confirmedHub != nil && confirmedHub != hub)
            let unconfirmedCache = activeHub == nil && (hasUnownedCache || cachedOwner != nil)
            // After targeting another hub or restarting with cached preferences, wait for the target hub's GET before
            // accepting edits so a full-snapshot PUT never overwrites remote changes made while offline or on another device.
            if wrongActiveHub || unconfirmedSwitch || unconfirmedCache {
                if activeHub != hub || activeLoadCount == 0 {
                    Task { await self.load(api) }
                }
                let reason = (activeHub == hub ? lastLoadError : nil) ?? String(localized: "Loading…")
                onFailure(reason)
                return
            }
            if activeHub == nil { activeHub = hub }
        }
        var p = prefs
        change(&p)
        cache(p, owner: api.map(HubKey.init))
        guard let api else { return }
        let hub = HubKey(api)
        guard hubBacked else {
            persistLocalPrefs(p, for: hub)
            return
        }
        let gen = hubGeneration
        seq += 1
        let mine = seq
        pendingSavesByHub[hub, default: 0] += 1
        let previous = saveTaskByHub[hub]
        saveTaskByHub[hub] = Task {
            await previous?.value // full snapshots must reach the hub in edit order, not merely update the UI in that order
            var reload = false
            do {
                let saved = try await api.putPersonalAgentPrefs(p)
                if activeHub == hub, hubGeneration == gen {
                    confirmedHub = hub
                    awaitingHubLoad = false
                    lastConfirmed = saved
                    if mine == seq { cache(saved, owner: hub) }
                }
            } catch let e as APIError where e.status == 404 || e.status == 405 {
                if activeHub == hub, hubGeneration == gen, mine == seq {
                    confirmedHub = hub
                    awaitingHubLoad = false
                    hubBacked = false
                    persistLocalPrefs(prefs, for: hub)
                }
            } catch {
                if activeHub == hub, hubGeneration == gen, mine == seq {
                    cache(lastConfirmed, owner: hub) // also clears an earlier unsaved edit; it does not depend on the recovery GET
                    if !error.isCancellation { onFailure(error.localizedDescription) }
                    reload = true
                }
            }
            let remaining = (pendingSavesByHub[hub] ?? 1) - 1
            if remaining <= 0 {
                pendingSavesByHub.removeValue(forKey: hub)
                saveTaskByHub.removeValue(forKey: hub)
            } else {
                pendingSavesByHub[hub] = remaining
            }
            if reload, activeHub == hub, hubGeneration == gen {
                await load(api) // no pending save here, so the read does not wait for this task itself
            }
        }
    }
}

extension APIClient {
    func personalAgentPrefs() async throws -> PersonalAgentPrefs {
        try await get("/api/v1/agents/prefs", as: PersonalAgentPrefs.self)
    }

    func putPersonalAgentPrefs(_ p: PersonalAgentPrefs) async throws -> PersonalAgentPrefs {
        try JSON.decoder.decode(PersonalAgentPrefs.self, from: try await request("PUT", "/api/v1/agents/prefs", body: p))
    }
}
