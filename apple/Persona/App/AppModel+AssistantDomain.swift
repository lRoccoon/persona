import Foundation
import Observation
import PersonaWire
import SwiftUI

/// One account and socket lifetime. The roster or the first default GET identifies the owner of unstamped
/// totals. Keep early named pushes separate until then, even if the roster and the GET are still in flight.
@Observable
final class AssistantSidebarTotals {
    private var counts: [String: Int] = [:]
    private var confirmedDefault: String?
    @ObservationIgnored private var versions: [String: Int] = [:]
    @ObservationIgnored private var lastDefaultRead = 0

    func count(manager: String?, defaultID: String?) -> Int? {
        counts[manager ?? defaultID ?? confirmedDefault ?? ""]
    }

    func push(_ count: Int, manager: String?, defaultID: String?, sequence: Int) {
        let owner = manager?.isEmpty == false ? manager : nil
        store(count, for: owner ?? defaultID ?? confirmedDefault ?? "", sequence: sequence)
    }

    func snapshot(_ sidebar: APIClient.AssistantState.Sidebar?, from reply: String?, requested: String?,
                  defaultID: String?, sequence: Int) {
        let owner = reply.flatMap { $0.isEmpty ? nil : $0 }
        if let expected = requested ?? defaultID, let owner, expected != owner { return }
        if requested == nil {
            guard sequence >= lastDefaultRead else { return }
            lastDefaultRead = sequence
            if let id = defaultID ?? owner { identifyDefault(id) }
        }
        store(sidebar?.unarchivedChatCount, for: requested ?? confirmedDefault ?? "", sequence: sequence)
    }

    /// A default push can precede both the roster and the first snapshot.
    func identifyDefault(_ id: String) {
        if confirmedDefault != id { confirmedDefault = id }
        if let version = versions.removeValue(forKey: "") {
            store(counts.removeValue(forKey: ""), for: id, sequence: version)
        }
    }

    private func store(_ count: Int?, for owner: String, sequence: Int) {
        guard sequence >= versions[owner, default: 0] else { return }
        // A repeated number and a newer snapshot with an omitted field both fence older responses.
        versions[owner] = sequence
        if counts[owner] != count { counts[owner] = count }
    }
}

/// App-wide state: server pairing, live connection, machines, sessions, interactions and per-session chats.

extension AppModel {
    /// per-manager optimistic conversation-group tag overrides applied (#45539).
    var assistantConversations: [Session] {
        let open = assistantLists(for: hub?.group ?? "").open
        return conversationGroupsPending.effectiveSessions(open, in: conversationOrderScope)
    }

    /// The archived ones (Archived), newest first.
    var archivedConversations: [Session] { assistantLists(for: hub?.group ?? "").archived }

    /// The health space's open conversations the hub has pushed, newest first (Health; `HealthModel` adds the hub's list).
    var healthConversations: [Session] { assistantLists(for: hub?.group ?? "").health }

    /// Reuse the same destination for extension home or history. Existing conversations never grant access to the composer.
    var showsHealthDestination: Bool {
        showsHealthDestination(probe: .shared, slots: .shared)
    }

    func showsHealthDestination(probe: HealthExtensionHomeProbe, slots: ExtensionSlots) -> Bool {
        Modules.registry.shellPage(id: SidebarRoute.healthPage) != nil
            || !healthConversations.isEmpty
            || hasDefaultHealthExtensionHome(probe: probe, slots: slots)
    }

    /// Whether the Hub's default Manager currently advertises `health/home`, independent of whichever secondary Manager
    /// is selected in the sidebar.
    func hasDefaultHealthExtensionHome(probe: HealthExtensionHomeProbe = .shared, slots: ExtensionSlots = .shared) -> Bool {
        let scope = HealthExtensionHomeProbe.scope(for: self)
        guard !scope.isDemo, scope.connected, scope.slotsSupported else { return false }
        if probe.matches(scope) {
            return probe.hasExtensionHome
        }
        if probe.hasPendingDefaultManagerSwitch(for: scope) {
            return false
        }
        return (scope.hubURL.isEmpty || slots.scope?.hub == scope.hubURL)
            && slots.scope?.group == scope.hubGroup
            && slots.scope?.manager == nil
            && HealthPlaceRouteResolver.hasHealthExtensionHomeSlot(in: slots.pages)
    }

    /// The domain spaces' open conversations the hub has pushed, newest first (`SpaceHomeModel` adds each space's list).
    var spaceConversations: [Session] { assistantLists(for: hub?.group ?? "").spaces }

    /// The two lists as of the last push, set only when they changed: a push about the agents (most of them) leaves
    /// the Persona page's conversations alone (`AssistantSidebar` was drawn again twice for each one, #390). For a group
    /// other than the one they were made for (the hub just changed), made from every session.
    func assistantLists(for group: String) -> AssistantLists {
        let shown = group == hub?.group ? assistantShown : nil
        return assistantLists.group == group && assistantLists.shown == shown ? assistantLists : AssistantLists(allSessions, group: group, shown: shown)
    }

    /// Whether this device writes its time zone to the hub: when it differs, and the user did not pick one by hand
    /// (#1855, on Android); a hub that never says follows the devices, as before.
    nonisolated static func syncsZone(_ st: APIClient.AssistantState, device zone: String) -> Bool {
        st.timezonePicked != true && !zone.isEmpty && st.timezone != zone
    }

    /// Whether an assistant snapshot must wake the launcher's readers: first sight, a scope change, an empty cache
    /// (a failed read must retry), or the periodic recheck for changes made on another device (there is no
    /// launcher-settings live event for apps).
    nonisolated static func shouldInvalidateAssistantLaunchers(signature: AssistantLauncherSignature,
                                                               lastSignature: AssistantLauncherSignature?,
                                                               lastInvalidation: Date?, hasCachedLaunchers: Bool,
                                                               now: Date) -> Bool {
        guard hasCachedLaunchers, lastSignature == signature, let lastInvalidation else { return true }
        return now.timeIntervalSince(lastInvalidation) >= assistantLauncherRecheckInterval
    }

    /// Loads the assistant config; with no remembered conversation, picks up the newest one.
    func refreshAssistant() async {
        guard let api else { return }
        let generation = assistantPageGeneration
        let totals = hub?.sidebarTotals
        let settingsRead = beginAssistantSettingsRead()
        func isCurrent() -> Bool { generation == assistantPageGeneration && showsPage(of: api) }
        do {
            var st = try await api.assistant(includingDeleted: true)
            guard isCurrent() else { return } // another group or manager was picked meanwhile
            // The captured store is retired on disconnect or account replacement. Pushes update only the number.
            totals?.snapshot(st.sidebar, from: st.manager, requested: api.shownManager,
                             defaultID: managerRoster?.defaultID, sequence: settingsRead)
            st.sidebar = nil
            let rows = api.stamp(st.conversations.map { row in
                var row = row
                if row.machineID.isEmpty { row.machineID = st.machineID }
                return row
            })
            st.conversations = keepingUndeletedConversations(rows, fallback: st.mainKey(group: api.group))
            let previousMain = assistantMain
            if !applyCollaborationRoles(st, sequence: settingsRead) {
                st.collaborationRoles = assistantConfig?.collaborationRoles
            }
            if settingsRead >= assistantRoleSnapshotApplied {
                assistantRoleSnapshotApplied = settingsRead
                assistantRoleSnapshotSequence &+= 1
            } else if let current = assistantConfig {
                st.leaders = current.leaders
                st.pinnedConversations = current.pinnedConversations
                st.conversationPinsSupported = current.conversationPinsSupported
                st.conversationPinsOrthogonal = current.conversationPinsOrthogonal
                st.conversationGroups = current.conversationGroups
                st.conversationGroupsConditional = current.conversationGroupsConditional
                st.conversationTagFilters = current.conversationTagFilters
            }
            // Unchanged settings tell no reader (and write no snapshot): the tree's pushes used to read them again.
            if st != assistantConfig { assistantConfig = st }
            // A different main for the manager that was cleared: the empty page is over, and someone looking at it
            // sees what the hub has. Another manager's refresh does not drop this one's flag.
            if mainClear.note(group: api.group, manager: assistantManagerID ?? "", mainSessionID: st.main),
               assistantCurrent == nil {
                assistantCurrent = assistantMain
            }
            if let current = assistantCurrent {
                let next = Self.followingMainRoute(current: current, previous: previousMain, updated: assistantMain, mainID: st.main)
                if next != current { assistantCurrent = next }
            }
            // Assistant snapshots are the settings-level refresh signal. Session.rev is deliberately not used here:
            // it ticks during transcript streaming and is not published through SessionCell to the composer.
            // Invalidate only the assistant picker; New Chat and Model Providers use launchersRevision instead.
            let signature = AssistantLauncherSignature(group: api.group, requestedManager: assistantManagerID,
                                                       respondingManager: st.manager, machineID: st.machineID,
                                                       launcher: st.launcher)
            let now = Date()
            if Self.shouldInvalidateAssistantLaunchers(signature: signature, lastSignature: lastAssistantLauncherSignature,
                                                       lastInvalidation: lastAssistantLauncherInvalidation,
                                                       hasCachedLaunchers: !assistantLauncherCache.isEmpty, now: now) {
                assistantLauncherCache = [:]
                assistantStarterCache.clear()
                assistantLauncherRequestRevision += 1
                lastAssistantLauncherSignature = signature
                lastAssistantLauncherInvalidation = now
            }
            // The Assistant response can win the race with both hello and the first sessions page. A complete
            // list or a legacy socket that sends whole lists remains authoritative once it is known.
            let usesSummaries = sessionLists.isPaged(api.group) ||
                (!api.config.isDemo && (hub?.surfaceCapabilitiesConfig == nil || hubFeatures.contains("sessions_list")))
            if usesSummaries, !st.conversations.isEmpty, !sessionLists.hasCompleteSessions(api.group) {
                landSessionSummaries(api.stamp(st.conversations), group: api.group)
            } else if !st.conversations.isEmpty {
                // Keep authoritative tags from `GET /api/v1/assistant` synchronized onto held session rows (#45539).
                syncConversationTags(from: st.conversations, group: api.group)
            }
            // Only on the very first launch: after New Chat the key exists but is empty, and the home page stays.
            #if os(iOS)
            if usesPhoneChats {
                phoneChats.resume(phoneChatScope, in: self)
                if assistantCurrent == nil, phoneChats.choice == .main, let main = assistantMain {
                    assistantCurrent = main
                }
                phoneChats.reconcile(in: self)
            }
            #endif
            let neverChosen = !usesPhoneChats && placeDefaults.object(forKey: "assistant.current") == nil
            if assistantCurrent == nil, neverChosen {
                if let main = assistantMain {
                    assistantCurrent = main
                } else if let newest = st.conversations.max(by: { ($0.updatedAt ?? .distantPast) < ($1.updatedAt ?? .distantPast) }) {
                    assistantCurrent = SessionKey(group: api.group, machineID: st.machineID, sessionID: newest.sessionID)
                }
            }
            // Routines and the assistant's sense of "now" follow this device's time zone (the Mac app writes its
            // own too; the hub keeps whichever came last), unless the user picked one by hand (#1855): then it stays.
            let tz = TimeZone.current.identifier
            if Self.syncsZone(st, device: tz), let updated = try? await api.setAssistant(timezone: tz) {
                guard isCurrent() else { return }
                assistantConfig = updated
            }
            guard isCurrent() else { return }
            await refreshDirectionInfo(api, leaders: st.leaders ?? [], generation: generation)
            guard isCurrent() else { return }
            // A hub that names no launcher gets the same retry state as a failed read (#4200): current hubs always
            // resolve one (their default), so an empty answer means an old hub — show Couldn't Load Settings instead of an
            // endless Reading or a made-up name.
            assistantConfigLoadFailed = (assistantConfig?.launcher ?? "").isEmpty
            // The tree is read on every hello and `directions` event; here only when none is held (a manager or hub
            // group was just picked, which clears it), off this read's path so the page does not wait for it.
            if directionTree == nil { Task { await refreshDirectionTree(api, followLeaders: false) } }
        } catch {
            // Settings that already name a launcher stay usable; with none held the page shows Couldn't Load Settings (#4200).
            if isCurrent(), (assistantConfig?.launcher ?? "").isEmpty { assistantConfigLoadFailed = true }
        }
    }

    /// The directions' names and outside metadata for `leaders`: none without leaders; a hub that cannot list them
    /// keeps what is held (or none), and the sidebar shows those conversations' titles. Counts come from the tree alone.
    func refreshDirectionInfo(_ api: APIClient, leaders: [String], generation: Int) async {
        guard !leaders.isEmpty else {
            if !directionNames.isEmpty { directionNames = [:] }
            outsideDirectionFallback = [:]
            let outside = directionTree?.outsideDirections ?? [:]
            if outside != outsideDirections { outsideDirections = outside }
            return
        }
        guard let list = try? await api.leaders(), generation == assistantPageGeneration, showsPage(of: api) else { return }
        let names = APIClient.directionNames(list)
        if names != directionNames { directionNames = names }
        // This response may land after the tree. Keep newly announced flat rows, but never replace a tree row's counts
        // and running state with the flat endpoint's metadata-only fallback (#8236).
        outsideDirectionFallback = APIClient.outsideDirections(list)
        let outside = outsideDirectionFallback.merging(directionTree?.outsideDirections ?? [:]) { _, tree in tree }
        if outside != outsideDirections { outsideDirections = outside }
    }

    /// What the To-dos and Agents pages' headers call direction `d`: its name, Secretary for the secretary group, else
    /// its leader conversation's title as the sidebar's lead row says it (New Chat when that has none either).
    func directionTitle(_ d: DirectionTree.Direction) -> String {
        if let name = directionNames[d.id], !name.isEmpty { return d.title(fallback: name) }
        let t = assistantConfig?.conversations.first { $0.sessionID == d.id }?.title ?? ""
        return d.title(fallback: t.isEmpty || t == "Claude Code" ? String(localized: "New Chat [Quick Actions ea4b29]") : t)
    }

    /// The hub's last acknowledged leader conversations, never the main one.
    var savedAssistantLeaders: [String] {
        let main = assistantConfig?.main
        return (assistantConfig?.leaders ?? []).filter { !$0.isEmpty && $0 != main }
    }

    /// The assistant's leader conversations (the sidebar's Directions), never the main one, in the hub's order
    /// or with a pending optimistic reorder or direction-to-pin conversion applied (#26887, #31269).
    var assistantLeaders: [String] {
        let main = assistantConfig?.main
        let scope = conversationOrderScope
        let ordered = LeaderOrderArrange.shared.shown(in: scope, saved: savedAssistantLeaders)
        return conversationPinsPending.effectiveLeaders(ordered, in: scope)
            .filter { !$0.isEmpty && $0 != main }
    }

    /// Whether the currently shown hub and manager support ordinary conversation pins (#31269).
    var conversationPinsSupported: Bool { assistantConfig?.conversationPinsSupported == true }

    /// Whether the currently shown hub and manager support orthogonal pins and directions (#32533):
    /// conversation-backed direction leads share the Pinned list with ordinary chats and can be pinned or unpinned
    /// without affecting direction supervision.
    var conversationPinsOrthogonal: Bool {
        assistantConfig?.conversationPinsSupported == true && assistantConfig?.conversationPinsOrthogonal == true
    }

    /// The hub's last acknowledged pinned conversations for the shown manager, excluding main and background supervisor
    /// (and, on legacy non-orthogonal hubs, active directions).
    var savedPinnedConversations: [APIClient.AssistantState.ConversationPin] {
        guard conversationPinsSupported else { return [] }
        let main = assistantConfig?.main
        let background = assistantConfig?.backgroundSupervisor
        let leaders = conversationPinsOrthogonal ? Set<String>() : Set(savedAssistantLeaders)
        var seen = Set<String>()
        return (assistantConfig?.pinnedConversations ?? []).filter { pin in
            let id = pin.conversationId
            return !id.isEmpty && id != main && id != background && !leaders.contains(id) && seen.insert(id).inserted
        }
    }

    /// The shown manager's pinned conversations in newest-pinned-first order, with per-manager pending optimistic
    /// mutations applied. Main and background supervisor remain excluded; active directions are allowed when
    /// `conversationPinsOrthogonal == true` and excluded on legacy hubs (#31269, #32533).
    var pinnedConversations: [APIClient.AssistantState.ConversationPin] {
        guard conversationPinsSupported else { return [] }
        var excluded = conversationPinsOrthogonal ? Set<String>() : Set(assistantLeaders)
        if let main = assistantConfig?.main, !main.isEmpty { excluded.insert(main) }
        if let background = assistantConfig?.backgroundSupervisor, !background.isEmpty { excluded.insert(background) }
        return conversationPinsPending.effectivePins(savedPinnedConversations, in: conversationOrderScope, excluding: excluded)
    }

    var pinnedConversationIDs: [String] { pinnedConversations.map(\.conversationId) }

    func isConversationPinned(_ id: String) -> Bool {
        !id.isEmpty && pinnedConversations.contains { $0.conversationId == id }
    }

    func isConversationPinPending(_ id: String) -> Bool {
        !id.isEmpty && conversationPinsPending.isPending(id, in: conversationOrderScope)
    }

    func resolvedPinMachineID(for id: String, override machineID: String? = nil) -> String {
        if let machineID, !machineID.isEmpty { return machineID }
        if let rowMachine = assistantConfig?.conversations.first(where: { $0.sessionID == id })?.machineID,
           !rowMachine.isEmpty {
            return rowMachine
        }
        return assistantConfig?.machineID ?? ""
    }

    /// Assistant mutations address the conversation by id only, even after it moved computers.
    func isUnlistedConversation(_ id: String) -> Bool {
        guard let group = hub?.group else { return false }
        return heldSessionKeys(group: group).contains { $0.sessionID == id && latest($0)?.unlisted == true }
    }

    /// Whether the currently shown hub and manager support atomic conditional sidebar conversation group writes (#25940, #45539).
    var conversationGroupsEditable: Bool { assistantConfig?.conversationGroupsConditional == true }

    /// Effective sidebar conversation groups for the shown manager, including any in-flight optimistic group creation (#45539).
    var sidebarConversationGroups: [ConversationGroup] {
        let saved = assistantConfig?.sidebarGroups ?? []
        return conversationGroupsPending.effectiveGroups(saved, in: conversationOrderScope)
    }

    /// Whether a sidebar conversation group write is currently in flight for the shown manager.
    var isConversationGroupWritePending: Bool {
        conversationGroupsPending.isPending(in: conversationOrderScope)
    }

    /// The custom sidebar group tag `session` currently belongs to (nil for pinned, archived, deleted, or ungrouped chats).
    func sidebarGroupTag(for session: Session) -> String? {
        guard session.archived != true, session.deleted != true, !isConversationPinned(session.sessionID) else { return nil }
        let tags = conversationGroupsPending.effectiveTags(session.tags, for: session.sessionID, in: conversationOrderScope)
        return ConversationGroups.groupOf(tags, in: sidebarConversationGroups)
    }

    /// Whether `session` can be moved into or out of a custom sidebar group (#45539):
    /// pinned chats are eligible directly without unpinning first; main chat, background supervisor,
    /// archived/deleted/unlisted chats, and hidden scheduled-task chats stay out.
    func canEditConversationGroup(_ session: Session, tasks: AssistantTaskChats = .none) -> Bool {
        guard conversationGroupsEditable, !session.unlisted,
              session.archived != true, session.deleted != true,
              !session.sessionID.isEmpty,
              session.sessionID != assistantConfig?.main,
              !isBackgroundSupervisor(session.sessionID),
              !session.isAsideChat, session.listedInAgents != true else { return false }
        if !recentTaskChats, AutoConversations.source(of: session, tasks: tasks) == .task { return false }
        if !conversationPinsOrthogonal, assistantLeaders.contains(session.sessionID) { return false }
        return true
    }

    /// Synchronizes authoritative conversation `tags` from `GET /api/v1/assistant` onto live session rows so sidebar
    /// grouping and delete protection reflect confirmed group writes immediately even before the next WS session push.
    func syncConversationTags(from conversations: [Session], group: String) {
        var tagsByID: [String: [String]?] = [:]
        for row in conversations where !row.sessionID.isEmpty {
            tagsByID[row.sessionID] = row.tags
        }
        guard !tagsByID.isEmpty else { return }
        var changed = false
        for (ref, var list) in sessionsByMachine where ref.group == group {
            var refChanged = false
            for idx in list.indices {
                let id = list[idx].sessionID
                guard let authoritative = tagsByID[id] else { continue }
                if list[idx].tags != authoritative {
                    list[idx].tags = authoritative
                    refChanged = true
                }
            }
            if refChanged {
                sessionsByMachine[ref] = list
                changed = true
            }
        }
        if changed { relistAssistant() }
    }

    /// Applies updated `tags` for conversation `id` on held session rows and `assistantConfig.conversations`
    /// once a hub write is confirmed.
    func applyConfirmedConversationTags(_ tags: [String]?, for id: String, group: String) {
        let normalized: [String]? = (tags?.isEmpty == false) ? tags : nil
        for (ref, var list) in sessionsByMachine where ref.group == group {
            var refChanged = false
            for idx in list.indices where list[idx].sessionID == id {
                if list[idx].tags != normalized {
                    list[idx].tags = normalized
                    refChanged = true
                }
            }
            if refChanged { sessionsByMachine[ref] = list }
        }
        if var cfg = assistantConfig, let idx = cfg.conversations.firstIndex(where: { $0.sessionID == id }) {
            cfg.conversations[idx].tags = normalized
            assistantConfig = cfg
        }
        relistAssistant()
    }

    /// Moves `session` into `group` (empty string removes it from its current sidebar group) via
    /// `PUT /api/v1/assistant/conversations/{id}/group` with CAS `expected_conversation_groups` (#45539).
    /// Moving a pinned chat atomically unpins and groups it on the hub, mirrored optimistically with full rollback on error.
    @discardableResult
    func moveConversationToGroup(_ session: Session, group rawGroup: String, color: String? = nil) async -> Bool {
        let id = session.sessionID
        guard !isUnlistedConversation(id) else { return false }
        guard let api, conversationGroupsEditable, !id.isEmpty,
              id != assistantConfig?.main, !isBackgroundSupervisor(id),
              session.archived != true, session.deleted != true else { return false }
        let scope = conversationOrderScope
        guard !conversationGroupsPending.isPending(in: scope) else { return false }
        let expected = assistantConfig?.sidebarGroups ?? []
        let target = rawGroup.trimmingCharacters(in: .whitespacesAndNewlines)
        let currentTags = conversationGroupsPending.effectiveTags(session.tags, for: id, in: scope)
        let created = !target.isEmpty && !expected.contains(where: { ExactText($0.tag) == ExactText(target) })
        if created {
            if case .failure(let validation) = ConversationGroups.validateNewGroup(name: target, existing: expected, chatTags: currentTags) {
                toast = Toast(validation.localizedDescription, style: .error)
                Haptics.error()
                return false
            }
        }
        let chosenColor = created ? (color ?? ConversationGroups.nextColor(expected)) : nil
        let nextGroups = created ? expected + [ConversationGroup(tag: target, color: chosenColor ?? ConversationGroups.nextColor(expected))] : expected
        let nextTags = ConversationGroups.movedTags(currentTags, groups: expected, to: target)
        let wasPinned = isConversationPinned(id)

        let groupToken = conversationGroupsPending.begin(groups: created ? nextGroups : nil, id: id, tags: nextTags, in: scope)
        let pinToken = wasPinned ? conversationPinsPending.begin(.unpin, id: id, in: scope) : nil
        Haptics.tap()
        do {
            _ = try await api.moveConversationToGroup(
                id,
                group: target,
                color: chosenColor,
                expected: expected,
                opID: UUID()
            )
            if showsPage(of: api), var cfg = assistantConfig {
                if created { cfg.conversationGroups = nextGroups }
                if wasPinned { cfg.pinnedConversations.removeAll { $0.conversationId == id } }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
                applyConfirmedConversationTags(nextTags, for: id, group: api.group)
            }
            conversationGroupsPending.finish(token: groupToken, in: scope)
            if let pinToken { conversationPinsPending.finish(id: id, token: pinToken, in: scope) }
            if showsPage(of: api) {
                await refreshAssistant()
                await refreshDirectionTree(api, followLeaders: false)
            }
            return true
        } catch {
            conversationGroupsPending.finish(token: groupToken, in: scope)
            if let pinToken { conversationPinsPending.finish(id: id, token: pinToken, in: scope) }
            if showsPage(of: api), Self.shouldRefreshAfterPinError(error) { await refreshAssistant() }
            show(error)
            return false
        }
    }

    /// Pins a conversation for navigation (#31269, #32533, #45539). When `conversationPinsOrthogonal == true`, active
    /// conversation-backed direction leads and sidebar-grouped conversations can be pinned directly; pinning a
    /// grouped conversation atomically removes its previous custom group tag on the hub while preserving resident status.
    /// Applies optimistic state scoped to the selected manager and rolls back on failure.
    func pinConversation(_ id: String, machineID: String? = nil) async {
        guard !isUnlistedConversation(id) else { return }
        guard let api, conversationPinsSupported, !id.isEmpty,
              id != assistantConfig?.main, !isBackgroundSupervisor(id),
              conversationPinsOrthogonal || !assistantLeaders.contains(id) else { return }
        let scope = conversationOrderScope
        let resolvedMachine = resolvedPinMachineID(for: id, override: machineID)
        let pin = APIClient.AssistantState.ConversationPin(conversationId: id, machineId: resolvedMachine)
        let token = conversationPinsPending.begin(.pin(pin), id: id, in: scope)
        // Pinning a grouped chat atomically removes its sidebar group tag on the hub (#45539): mirror optimistically.
        let savedGroups = assistantConfig?.sidebarGroups ?? []
        let liveTags = assistantLists(for: api.group).open.first(where: { $0.sessionID == id })?.tags
            ?? assistantConfig?.conversations.first(where: { $0.sessionID == id })?.tags
        let clearedTags: [String]? = ConversationGroups.groupOf(liveTags, in: savedGroups) != nil
            ? ConversationGroups.movedTags(liveTags, groups: savedGroups, to: "")
            : nil
        let groupToken = clearedTags.map { conversationGroupsPending.begin(groups: nil, id: id, tags: $0, in: scope) }
        Haptics.tap()
        do {
            let receipt = try await api.pinConversation(id)
            if showsPage(of: api), var cfg = assistantConfig, receipt.pinned {
                if !cfg.pinnedConversations.contains(where: { $0.conversationId == id }) {
                    cfg.pinnedConversations.insert(pin, at: 0)
                }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
                if let clearedTags {
                    applyConfirmedConversationTags(clearedTags, for: id, group: api.group)
                }
            }
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if let groupToken { conversationGroupsPending.finish(token: groupToken, in: scope) }
            if showsPage(of: api) {
                await refreshAssistant()
                await refreshDirectionTree(api, followLeaders: false)
            }
        } catch {
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if let groupToken { conversationGroupsPending.finish(token: groupToken, in: scope) }
            if showsPage(of: api), Self.shouldRefreshAfterPinError(error) { await refreshAssistant() }
            show(error)
        }
    }

    /// Removes an ordinary conversation pin (#31269). Applies immediately and rolls back on failure.
    func unpinConversation(_ id: String) async {
        guard !isUnlistedConversation(id) else { return }
        guard let api, conversationPinsSupported, !id.isEmpty else { return }
        let scope = conversationOrderScope
        let token = conversationPinsPending.begin(.unpin, id: id, in: scope)
        Haptics.tap()
        do {
            let receipt = try await api.unpinConversation(id)
            if showsPage(of: api), var cfg = assistantConfig, !receipt.pinned {
                cfg.pinnedConversations.removeAll { $0.conversationId == id }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
            }
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if showsPage(of: api) {
                await refreshAssistant()
                await refreshDirectionTree(api, followLeaders: false)
            }
        } catch {
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if showsPage(of: api), Self.shouldRefreshAfterPinError(error) { await refreshAssistant() }
            show(error)
        }
    }

    /// Ends a conversation-backed direction and keeps it pinned atomically (`POST …/directions/{id}/end-and-pin`).
    /// Never falls back to legacy `/end` when the hub/manager refuses or lacks support (#31269).
    func endDirectionAndPin(_ id: String, machineID: String? = nil) async {
        guard !isUnlistedConversation(id) else { return }
        guard let api, conversationPinsSupported, !id.isEmpty,
              id != assistantConfig?.main, !isBackgroundSupervisor(id) else { return }
        let scope = conversationOrderScope
        LeaderOrderArrange.shared.clearPending(in: scope)
        let resolvedMachine = machineID?.isEmpty == false ? machineID!
            : (assistantConfig?.conversations.first { $0.sessionID == id }?.machineID.isEmpty == false
                ? assistantConfig?.conversations.first { $0.sessionID == id }?.machineID ?? ""
                : assistantConfig?.machineID ?? "")
        let pin = APIClient.AssistantState.ConversationPin(conversationId: id, machineId: resolvedMachine)
        let token = conversationPinsPending.begin(.endDirectionAndPin(pin), id: id, in: scope)
        Haptics.tap()
        do {
            let receipt = try await api.endDirectionAndPin(id)
            if showsPage(of: api), var cfg = assistantConfig {
                if receipt.ended {
                    cfg.leaders?.removeAll { $0 == id }
                }
                if receipt.pinned, !cfg.pinnedConversations.contains(where: { $0.conversationId == id }) {
                    cfg.pinnedConversations.insert(pin, at: 0)
                }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
            }
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if showsPage(of: api) {
                await refreshAssistant()
                toast = Toast(String(localized: "Moved to Pinned [Conversation Pins]"), style: .success)
            }
        } catch {
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if showsPage(of: api), Self.shouldRefreshAfterPinError(error) { await refreshAssistant() }
            show(error)
        }
    }

    nonisolated static func shouldRefreshAfterPinError(_ error: Error) -> Bool {
        guard let apiError = error as? APIError else { return false }
        return apiError.status == 409 || apiError.status == 410 || apiError.status == 404
    }

    /// Makes conversation `id` a direction on the hub, or ends it (#4331, #32533): the hub's new list is read back,
    /// and an error is shown as it is. In orthogonal mode, promoting a non-pinned chat defaults to pinning it
    /// optimistically while ending a direction preserves its current pin state.
    func setDirectionLead(_ id: String, _ lead: Bool) async {
        guard !isUnlistedConversation(id) else { return }
        guard let api else { return }
        let scope = conversationOrderScope
        let orthogonal = conversationPinsOrthogonal
        let shouldDefaultPin = lead && orthogonal && !id.isEmpty
            && id != assistantConfig?.main && !isBackgroundSupervisor(id) && !isConversationPinned(id)
        let optimisticPin = shouldDefaultPin
            ? APIClient.AssistantState.ConversationPin(conversationId: id, machineId: resolvedPinMachineID(for: id))
            : nil
        let pinToken = optimisticPin.map { conversationPinsPending.begin(.pin($0), id: id, in: scope) }
        LeaderOrderArrange.shared.clearPending(in: scope)
        Haptics.tap()
        do {
            if lead { try await api.makeDirection(id) } else { try await api.endDirection(id) }
            if showsPage(of: api), var cfg = assistantConfig {
                if lead {
                    var leaders = cfg.leaders ?? []
                    if !leaders.contains(id) { leaders.append(id) }
                    cfg.leaders = leaders
                    if let optimisticPin,
                       !cfg.pinnedConversations.contains(where: { $0.conversationId == id }) {
                        cfg.pinnedConversations.insert(optimisticPin, at: 0)
                    }
                } else {
                    cfg.leaders?.removeAll { $0 == id }
                }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
            } else {
                assistantRoleSnapshotSequence &+= 1
            }
            if let pinToken {
                conversationPinsPending.finish(id: id, token: pinToken, in: scope)
            } else if lead && !orthogonal {
                conversationPinsPending.clear(id: id, in: scope)
            }
            if showsPage(of: api) {
                await refreshAssistant()
                toast = Toast(lead ? String(localized: "Direction Set [Conversation Pins]")
                                   : String(localized: "Direction Ended [Conversation Pins]"), style: .success)
            }
        } catch {
            if let pinToken {
                conversationPinsPending.finish(id: id, token: pinToken, in: scope)
            }
            show(error)
        }
    }

    func setSidebarConversationTreeEnabled(_ enabled: Bool) {
        guard sidebarConversationTreeEnabled != enabled else { return }
        directionTreeReadConversationHomes = false
        directionTreeLanded = directionTreeAsk
        sidebarConversationTreePreference.wrappedValue = enabled
        Task { await refreshDirectionTree() }
    }

    /// Reads the hub's direction tree again (#4352, `directionTree`, the one copy every page draws): on the hub's
    /// `directions` push, on every (re)connect and with the assistant. It also carries the directions' order and names.
    /// The tree answers for the default manager alone, so another manager's page keeps what
    /// `GET /api/v1/assistant/leaders` gave it and holds no tree. A hub older than the tree (404) has none; another
    /// failure (offline) keeps what is held. Only an answer newer than the last one taken applies, and a read that fails
    /// moves neither number, so it never makes an earlier good answer count as stale.
    /// `followLeaders` false (read from `refreshAssistant` itself): a direction the conversations do not list yet does
    /// not read the assistant again.
    func refreshDirectionTree(_ from: APIClient? = nil, followLeaders: Bool = true) async {
        guard let api = from ?? api, assistantShows(nil), showsPage(of: api) else { return }
        directionTreeAsk += 1
        let ask = directionTreeAsk
        let roleSnapshotBeforeTree = assistantRoleSnapshotSequence
        let conversationHomes = sidebarConversationTreeEnabled
        let read: DirectionTree?
        do { read = try await api.directionsTree(conversationHomes: conversationHomes) } catch { return }
        guard ask > directionTreeLanded, conversationHomes == sidebarConversationTreeEnabled,
              assistantShows(nil), showsPage(of: api) else { return }
        directionTreeLanded = ask
        // The filed sessions (#11516) go to their own boxes: the tree's readers redraw only when the tree they draw
        // changed, not on a filed session's turn.
        let taken = read.map { DirectionFilings.shared.takeFiled($0) }
        if taken != directionTree { directionTree = taken }
        let showConversationHomes = conversationHomes && taken != nil
        if showConversationHomes != directionTreeReadConversationHomes {
            directionTreeReadConversationHomes = showConversationHomes
        }
        let outside = outsideDirectionFallback.merging(taken?.outsideDirections ?? [:]) { _, tree in tree }
        if outside != outsideDirections { outsideDirections = outside }
        // A 404 rolls back to the flat endpoint's names and targets only; a transport failure above keeps both copies.
        guard let tree = read else { return }
        let names = tree.leaderNames
        if names != directionNames { directionNames = names }
        // Never let a direction-tree response started before a newer full profile snapshot overwrite the authoritative
        // `leaders` / `pinnedConversations` role state (#31269).
        let ids = tree.leaders.map(\.id)
        if roleSnapshotBeforeTree == assistantRoleSnapshotSequence,
           ids != savedAssistantLeaders, var cfg = assistantConfig {
            let pinnedIDs = Set(cfg.pinnedConversations.map(\.conversationId))
            if !cfg.conversationPinsOrthogonal && ids.contains(where: { pinnedIDs.contains($0) }) {
                if followLeaders { await refreshAssistant() }
                return
            }
            cfg.leaders = ids
            assistantConfig = cfg
        }
        // An unlisted conversation-backed direction needs the whole settings read so its row appears without a relaunch.
        // An outside direction is already complete here: treating its opaque id as a missing conversation would reread
        // the assistant after every tree push (#8236). Each is read for once: a direction whose conversation the settings
        // never list (archived, on another computer, in another space) would otherwise reread them on every push.
        let known = Set((assistantConfig?.conversations ?? []).map(\.sessionID))
        let unread = tree.unlistedConversations(known: known).subtracting(directionsReadFor)
        if followLeaders, !unread.isEmpty {
            directionsReadFor.formUnion(unread)
            await refreshAssistant()
        }
    }

    /// The Couldn't Load Settings retry: the page flips back to Reading at once, and repeated taps share the one request (#4200).
    func retryAssistantLoad() {
        guard assistantRetryInFlight == nil else { return }
        assistantConfigLoadFailed = false
        assistantRetryInFlight = Task {
            await refreshAssistant()
            assistantRetryInFlight = nil
        }
    }

    /// The main conversation (the Persona tab's long-running one), when the hub has one.
    var assistantMain: SessionKey? {
        assistantConfig?.mainKey(group: hub?.group ?? "")
    }

    /// Follow a confirmed main-route move only while the user is looking at the main conversation. The persisted
    /// `assistant.current` may be one route ahead of a throttled on-disk Assistant snapshot, so matching the main
    /// session ID is enough to recognize that current key. A deliberately opened side conversation stays where it is.
    static func followingMainRoute(current: SessionKey?, previous: SessionKey?, updated: SessionKey?,
                                   mainID: String? = nil) -> SessionKey? {
        guard let mainID, !mainID.isEmpty, let current, let updated, current != updated else { return current }
        let currentlyMain: Bool
        if let previous, previous.sessionID == current.sessionID { currentlyMain = true }
        else if previous == nil, current.sessionID == mainID { currentlyMain = true }
        else { currentlyMain = false }
        return currentlyMain ? updated : current
    }

    /// Shows a Persona conversation from another page (Scheduled Tasks' Run Now / its own conversation): the Persona tab or the
    /// shell's Assistant, back at the conversation even from a page pushed on it or the shell's Settings sheet.
    /// Another assistant's conversation opens as itself: the current assistant stays (docs/assistant/managers.md
    /// "Clients"), and its requests go to its own manager, as the hub routes a conversation's. `manager`: whose it is
    /// while the app hasn't listed it (an inbox item's), kept for its links, offline note and name, not switched to.
    func openAssistantConversation(_ key: SessionKey, manager: String? = nil) {
        guard !isDeletedConversation(key) else { return }
        if let manager, !manager.isEmpty { assistantItemManagers[key] = manager }
        shellSettings = false
        selectedTab = .assistant
        selectHub(key.group)
        assistantCurrent = key
        assistantReveal += 1
    }

    /// Sends text to Persona' main conversation (starting it when there is none) and opens the Persona tab: how other
    /// pages hand something to Persona with its context.
    func askPersona(_ text: String) async {
        guard let api else { return }
        if let m = assistantManagerOffline {
            toast = Toast(ManagerOfflineNote.text(m), style: .error)
            return
        }
        selectedTab = .assistant
        assistantReveal += 1
        do {
            if let main = assistantMain { // an ended one is resumed by the hub
                assistantCurrent = main
                try await sendDirect(api, main, text: text)
            } else {
                // Settings not read yet: whether it has a main conversation is unknown, and a plain one replaces none.
                let makesMain = assistantConfig != nil
                let s = try await AssistantStart.run(receipts: hubFeatures.contains(AssistantStart.feature)) { op in
                    try await api.startConversation(prompt: text, main: makesMain, opID: op)
                }
                began(s, text: text)
                assistantCurrent = s.key
                await refreshAssistant()
            }
            Haptics.success()
        } catch {
            show(error)
        }
    }

    /// The new-conversation page is showing: have the hub start claude now, so the first message answers sooner.
    func warmAssistant(launcher: String?) async {
        guard let api, assistantManagerOffline == nil else { return }
        if let w = warmed, w.launcher == launcher, w.manager == api.shownManager, Date().timeIntervalSince(w.at) < 180 { return }
        warmed = (launcher, api.shownManager, Date())
        if let r = try? await api.warmAssistant(launcher: launcher), hubFeatures.contains(AssistantReadiness.feature), showsPage(of: api) {
            readiness.land(r, modelPick: assistantMain.flatMap { session($0) }?.modelPick)
        }
    }


    /// Something the readiness depends on changed (a computer added or confirmed, a provider saved, pairing done):
    /// ask again now. Nothing on a hub without readiness.
    func readinessChanged() {
        guard hubFeatures.contains(AssistantReadiness.feature) else { return }
        Task { await readiness.refresh(api: api, force: true, modelPick: assistantMain.flatMap { session($0) }?.modelPick) }
    }

    /// Settings › Assistant › notify main-chat tasks only in the main chat (#1731). Shown at once, put back if the hub says no; tasks already
    /// started keep how they were made.
    func setMainTasksQuiet(_ on: Bool) async {
        guard let api, var shown = assistantConfig else { return }
        let was = shown.mainTasksQuiet
        shown.mainTasksQuiet = on
        assistantConfig = shown
        do {
            let st = try await api.setAssistant(mainTasksQuiet: on)
            guard showsPage(of: api) else { return }
            assistantConfig = st
        } catch {
            if showsPage(of: api) { assistantConfig?.mainTasksQuiet = was }
            show(error)
        }
    }

    /// Assistant Profile › Agent Follow-Up or Labs saved one of its settings (#7005, #18885): the hub's answer is the
    /// assistant's settings from now on, so the rest of the app reads what was saved.
    func assistantSettingsSaved(_ st: APIClient.AssistantState) {
        assistantSettingsReadSaved(st, sequence: beginAssistantSettingsRead())
    }

    func beginAssistantSettingsRead() -> Int {
        assistantSettingsReadSequence &+= 1
        return assistantSettingsReadSequence
    }

    @discardableResult
    func assistantSettingsReadSaved(_ st: APIClient.AssistantState, sequence: Int) -> Bool {
        guard applyCollaborationRoles(st, sequence: sequence) else { return false }
        if sequence >= assistantRoleSnapshotApplied {
            assistantRoleSnapshotApplied = sequence
            assistantRoleSnapshotSequence &+= 1
        }
        var st = st
        st.sidebar = nil // Settings saves are not main-space reads and must never replace a newer live count.
        if assistantConfig != st {
            assistantConfig = st
            if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
        }
        return true
    }

    func applyCollaborationRoles(_ state: APIClient.AssistantState, sequence: Int) -> Bool {
        guard sequence >= collaborationRolesAppliedSequence else { return false }
        collaborationRolesAppliedSequence = sequence
        let manager = state.manager.flatMap { $0.isEmpty ? nil : $0 }
        setCollaborationRolesManager(state.collaborationRoles == true ? manager : nil)
        return true
    }

    func setCollaborationRolesManager(_ manager: String?) {
        guard manager != collaborationRolesManager else { return }
        let reload = manager != nil && (modelRoles.catalog != nil || modelRoles.isLoading)
        modelRoles.reset()
        collaborationRolesManager = manager
        if reload { Task { await modelRoles.load() } }
    }

    /// Whether an `assistant_settings` broadcast concerns the assistant currently shown.
    /// The hub stamps `manager` even for the built-in assistant (docs/protocol/protocol.md).
    nonisolated static func assistantSettingsConcerns(eventManager: String?, shownManager: String?,
                                                      defaultManager: String?, loadedManager: String?) -> Bool {
        let event = eventManager?.isEmpty == false ? eventManager : nil
        guard let event else { return shownManager?.isEmpty != false }
        if let shown = shownManager, !shown.isEmpty { return event == shown }
        if let loaded = loadedManager, !loaded.isEmpty { return event == loaded }
        if let defaultID = defaultManager, !defaultID.isEmpty { return event == defaultID }
        return true
    }

    /// Another device updated assistant settings or Labs switches: refresh if it targets the currently shown assistant.
    func assistantSettingsChanged(manager: String?) {
        // Always refresh hub recording capabilities/toggles regardless of the currently shown assistant manager.
        RecordingSync.shared.assistantSettingsChanged()
        guard Self.assistantSettingsConcerns(eventManager: manager, shownManager: assistantManagerID,
                                             defaultManager: managerRoster?.defaultID,
                                             loadedManager: assistantConfig?.manager) else { return }
        collaborationRolesAppliedSequence = beginAssistantSettingsRead()
        assistantSettingsRevision &+= 1
        if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
        Task { await refreshAssistant() }
    }

    /// Resolves whether background activity folds from the governed placement leaf first and the legacy profile
    /// setting as the fallback. An absent leaf (older hub or placements not loaded) and an absent legacy field both
    /// default to folded.
    nonisolated static func backgroundFolded(placement: Bool?, assistant: Bool?) -> Bool {
        placement ?? assistant ?? true
    }

    /// Whether the main conversation folds its background rounds (docs/apple/ios.md "Background rounds"): consumes
    /// the governed `core/message.background-activity` leaf for the session's hub when it is present, otherwise the
    /// legacy `assistant.main_background_folded` value (on unless the hub says off, including an older hub).
    func backgroundFolded(for group: String?) -> Bool {
        let target = group.flatMap { link($0) } ?? hub
        return Self.backgroundFolded(placement: target?.backgroundActivityFolded,
                                     assistant: assistantConfig?.backgroundFolded)
    }

    /// Whether the main conversation folds its background rounds for the displayed hub group.
    var mainBackgroundFolded: Bool { backgroundFolded(for: hubGroup) }

    /// Whether `key` is within the background-fold conversation scope: main conversation or a direction leader.
    func isBackgroundFoldConversation(_ key: SessionKey) -> Bool {
        let configured = assistantConfig?.conversations.first(where: { $0.sessionID == key.sessionID })?.assistant
        let mainID = assistantMain?.sessionID
        let leaders = Set(assistantLeaders)
        let isFoldConversation = (mainID.map { !$0.isEmpty && key.sessionID == $0 } ?? false) || leaders.contains(key.sessionID)
        let assistant = session(key)?.assistant ?? configured ?? isFoldConversation
        return ChatLines.foldsBackground(assistant: assistant, conversation: key.sessionID,
                                         main: mainID, on: true, leaders: leaders)
    }

    /// Whether the target conversation's history manager supports `fold_classes` / `timeline_meta`
    /// (`assistant_timeline_v1`). Public placement capabilities and target history capabilities may come from
    /// different managers, so a non-default assistant fails closed unless its own roster entry advertises support.
    func historySupportsFoldClasses(for group: String?) -> Bool {
        guard let target = group.flatMap({ link($0) }) ?? hub else { return false }
        if let managerID = assistantManagerID, let roster = managerRosters[target.group] {
            let isDefault = roster.defaultID == managerID
            if let manager = roster.managers.first(where: { $0.id == managerID }) {
                if let explicit = manager.assistantTimelineV1 { return explicit }
                return isDefault && target.features.contains(UIPlacementHello.assistantTimelineFeature)
            }
            return false
        }
        return target.features.contains(UIPlacementHello.assistantTimelineFeature)
    }

    /// Active read-only timeline fold policy for `key` under contract §2.3 (main conversation and direction leaders
    /// only; excludes detached background-activity drawer and non-eligible conversations). Returns nil unless
    /// `ui_placements_timeline_v2`, `layout.timeline.adopted == true`, and history `fold_classes` support are all present.
    func timelineFoldPolicy(for key: SessionKey) -> UIPlacementTimelinePolicy? {
        guard isBackgroundFoldConversation(key) else { return nil }
        if key.sessionID == assistantMain?.sessionID, assistantConfig?.mainBackgroundToNotifications == true {
            return nil
        }
        guard let target = link(key.group) ?? hub else { return nil }
        return target.activeTimelinePolicy(historySupportsFoldClasses: historySupportsFoldClasses(for: key.group))
    }

    /// History list/pagination fold query for `key`: uses `fold_classes` + `timeline_meta=1` when timeline folding is
    /// active, otherwise keeps the legacy `fold_background=1` query untouched.
    func historyFoldQuery(for key: SessionKey) -> UIPlacementTimelineHistoryQuery {
        UIPlacementTimelinePolicy.historyQuery(policy: timelineFoldPolicy(for: key),
                                               legacyFoldBackground: requestsBackgroundFolds(key))
    }

    /// Whether `key`'s list reads ask a newer hub for server-side background folds (`fold_background=1`): the main
    /// conversation or a direction leader in the default folded mode. Incremental `after_seq`, range reads and
    /// export/full-log reads leave it off, and older hubs ignore it.
    func requestsBackgroundFolds(_ key: SessionKey) -> Bool {
        let configured = assistantConfig?.conversations.first(where: { $0.sessionID == key.sessionID })?.assistant
        let mainID = assistantMain?.sessionID
        let leaders = Set(assistantLeaders)
        let isFoldConversation = (mainID.map { !$0.isEmpty && key.sessionID == $0 } ?? false) || leaders.contains(key.sessionID)
        let assistant = session(key)?.assistant ?? configured ?? isFoldConversation
        return ChatLines.foldsBackground(assistant: assistant, conversation: key.sessionID,
                                         main: mainID, on: backgroundFolded(for: key.group), leaders: leaders)
    }

    /// Settings › Assistant › Fold Background Rounds. Shown at once, put back if the hub says no.
    func setMainBackgroundFolded(_ on: Bool) async {
        guard let api, var shown = assistantConfig else { return }
        let was = shown.mainBackgroundFolded
        shown.mainBackgroundFolded = on
        assistantConfig = shown
        hub?.refreshBackgroundActivityPlacement()
        do {
            let st = try await api.setAssistant(mainBackgroundFolded: on)
            guard showsPage(of: api) else { return }
            assistantConfig?.mainBackgroundFolded = st.mainBackgroundFolded
            hub?.refreshBackgroundActivityPlacement()
        } catch {
            if showsPage(of: api) { assistantConfig?.mainBackgroundFolded = was }
            hub?.refreshBackgroundActivityPlacement()
            show(error)
        }
    }

    /// Follow-ups in Assistant and Agents queue by default. Show a change immediately and roll it back if
    /// the hub refuses or does not confirm the write.
    func setInterjectBackground(_ on: Bool) async {
        guard let api, var shown = assistantConfig, shown.interjectBackground != nil, shown.interjectBackground != on else { return }
        let was = shown.interjectBackground
        let owner = shown.manager
        shown.interjectBackground = on
        assistantConfig = shown
        do {
            let st = try await api.setAssistant(APIClient.AssistantConfigBody(interjectBackground: on))
            guard showsPage(of: api), (owner ?? "").isEmpty || assistantConfig?.manager == owner else { return }
            let ownerMatches = (owner ?? "").isEmpty || st.manager == owner
            if !ownerMatches || st.interjectBackground != on {
                assistantConfig?.interjectBackground = ownerMatches ? (st.interjectBackground ?? was) : was
                show(URLError(.badServerResponse))
                return
            }
            assistantConfig?.interjectBackground = st.interjectBackground
        } catch {
            if showsPage(of: api), (owner ?? "").isEmpty || assistantConfig?.manager == owner {
                assistantConfig?.interjectBackground = was
            }
            show(error)
        }
    }

    /// Change only the main conversation's relay policy. Apply it to the transcript after this hub confirms the write.
    func setRoutineRelayReplies(_ on: Bool) async {
        guard let api, let current = assistantConfig?.foldRoutineRelayReplies, current != on else { return }
        do {
            let state = try await api.setAssistant(APIClient.AssistantConfigBody(foldRoutineRelayReplies: on))
            guard showsPage(of: api) else { return }
            assistantConfig?.foldRoutineRelayReplies = state.foldRoutineRelayReplies
            if state.foldRoutineRelayReplies != on { show(URLError(.badServerResponse)) }
        } catch {
            if showsPage(of: api) { show(error) }
        }
    }

    /// Whether the sidebar's Recent lists the scheduled tasks' chats too (#8324): off until the hub says on, an older hub
    /// and settings not read yet included.
    var recentTaskChats: Bool { assistantConfig?.recentTaskChats ?? false }

    /// Show Scheduled Task Chats (#8324), from Settings or All Chats' menu: one value on the hub for all of the user's
    /// devices. Shown at once, put back if the hub says no.
    func setRecentTaskChats(_ on: Bool) async {
        guard let api, var shown = assistantConfig, shown.recentTaskChats != on else { return }
        let was = shown.recentTaskChats
        shown.recentTaskChats = on
        assistantConfig = shown
        do {
            let st = try await api.setAssistant(APIClient.AssistantConfigBody(recentTaskChats: on))
            guard showsPage(of: api) else { return }
            assistantConfig = st
        } catch {
            if showsPage(of: api) { assistantConfig?.recentTaskChats = was }
            show(error)
        }
    }

    /// The hub's answer to a conversation-order write (#23285, `ConversationArrange`), kept in the held settings of the
    /// hub and assistant it was written to only.
    func keepConversationOrder(_ order: [String], from api: APIClient) {
        guard showsPage(of: api), assistantConfig != nil else { return }
        let kept = order.isEmpty ? nil : order
        if assistantConfig?.conversationOrder != kept { assistantConfig?.conversationOrder = kept }
    }

    /// The hub's answer to a pinned-direction order write (#26887, `LeaderOrderArrange`), kept in the held settings of
    /// the hub and assistant it was written to only.
    func keepLeaderOrder(_ order: [String], from api: APIClient) {
        guard showsPage(of: api), assistantConfig != nil else { return }
        assistantRoleSnapshotSequence &+= 1
        if assistantConfig?.leaders != order { assistantConfig?.leaders = order }
    }

    /// The places changed on the hub (`assistant_pages`, the Dashboards switch): read them again. A change that comes while
    /// a read is under way makes one more read after it, so a burst costs two reads and the last answer is the newest.
    func extensionPlacesChanged() {
        guard assistantManagerID == nil else { return }
        pendingExtensionPlaces = ExtensionSlots.source(self)
        guard !extensionPlacesReading else { return }
        extensionPlacesReading = true
        Task {
            while let source = pendingExtensionPlaces {
                pendingExtensionPlaces = nil
                if source == ExtensionSlots.source(self) { await reloadExtensionPlaces(source) }
            }
            extensionPlacesReading = false
        }
    }

    /// Whether Settings › Assistant shows Let Persona Make Dashboards (#15017): the hub announces Dashboards and the
    /// default assistant is shown.
    var dashboardsOffered: Bool { DashboardsUI.offered(features: hubFeatures, manager: assistantManagerID) }

    /// Let Persona make dashboards (#15017): off until the hub says on (an absent field is off). Shown at once, put back
    /// if the hub says no; once the hub has it, the places are read again (with the switch off the Dashboards place goes).
    func setDashboards(_ on: Bool) async {
        guard let api, var shown = assistantConfig, (shown.dashboards ?? false) != on else { return }
        let was = shown.dashboards
        shown.dashboards = on
        assistantConfig = shown
        do {
            let st = try await api.setAssistant(APIClient.AssistantConfigBody(dashboards: on))
            guard showsPage(of: api) else { return }
            assistantConfig?.dashboards = st.dashboards ?? on
            extensionPlacesChanged()
        } catch {
            if showsPage(of: api) { assistantConfig?.dashboards = was }
            show(error)
        }
    }

    /// Whether conversation `id` is the hub's built-in background supervisor (#5083, docs/assistant/unified-entry.md
    /// "Background supervisor"): its row has no Archive, End or Pin (the hub refuses the first and the last).
    func isBackgroundSupervisor(_ id: String) -> Bool { assistantConfig?.isBackgroundSupervisor(id) ?? false }

    /// Settings › Assistant › Main Chat Supervises Its Own Tasks (#5083): on, the main conversation follows up the
    /// tasks no leader supervises instead of the background supervisor. Shown at once, put back if the hub says no;
    /// supervision messages already sent stay where they went.
    func setMainSupervisesOwnTasks(_ on: Bool) async {
        guard let api, var shown = assistantConfig else { return }
        let was = shown.mainSupervisesOwnTasks
        shown.mainSupervisesOwnTasks = on
        assistantConfig = shown
        do {
            let st = try await api.setAssistant(mainSupervisesOwnTasks: on)
            guard showsPage(of: api) else { return }
            assistantConfig = st
        } catch {
            if showsPage(of: api) { assistantConfig?.mainSupervisesOwnTasks = was }
            show(error)
        }
    }



    /// Another group was picked for the hub-level pages: their data starts over from that group's.
    func hubChanged() {
        assistantPageGeneration += 1
        collaborationRolesAppliedSequence = beginAssistantSettingsRead()
        setCollaborationRolesManager(nil)
        directionsReadFor = []
        directionNames = [:]
        ModuleState.shared.follow(hub?.group ?? "", features: hub?.currentFeatures ?? []) // the modules this hub allows (#13849)
        RecordingModule.tellSurfaces(awaitingHello: hub?.isAwaitingHello ?? true)
        if let g = hub?.group {
            assistantConfig = heldAssistant(g)
        }
        directionTree = nil // the other hub's to-dos and sessions; `refreshAssistant` below reads this one's
        directionTreeReadConversationHomes = false
        textLookup.reset() // the other hub's lookup extension, or none; nothing of the last hub's carries over
        outsideDirections = [:]
        outsideDirectionFallback = [:]
        directionTreeLanded = directionTreeAsk // and a read already under way answers for the other one
        DirectionFilings.shared.forget() // moves out to the other hub
        // The picked group's settings are read again: until that read finishes, the page shows its loading state.
        assistantConfigLoadFailed = false
        #if os(iOS)
        if usesPhoneChats { phoneChats.resume(phoneChatScope, in: self) }
        #endif
        if !usesPhoneChats, let a = assistantCurrent, a.group != hub?.group { assistantCurrent = assistantMain }
        InboxStore.shared.forget()
        TasksStore.shared.forget()
        InboxStore.shared.reload()
        TodoStore.shared.forget()
        TodoStore.shared.reload()
        SavedPromptStore.shared.forget()
        #if os(iOS)
        LarkMeetingJoinModel.shared.syncHubState()
        let activeGroup = hub?.group ?? ""
        let activeMembers = registry.members(activeGroup)
        let activeHubID = hub?.hello.hubID ?? (activeMembers.count == 1 ? activeMembers.first?.hubID : nil)
        HealthBackgroundEligibility.shared.selectActiveHub(
            group: activeGroup,
            hubID: activeHubID,
            isDemo: hub?.isDemo == true
        )
        HealthSummaryObserver.shared.sync()
        HealthSampleWatcher.shared.start()
        workoutReports.handleHubChanged(model: self)
        refreshSavedPromptPlacements()
        #endif
        SavedPromptStore.shared.reload()
        ConversationTopicsStore.shared.forget()
        WebPublishingAvailability.shared.reset()
        if let hub, !hub.isDemo {
            WebPublishingAvailability.shared.refresh(api: hub.api, group: hub.group)
        }
        #if os(iOS)
        refreshStarred(reset: true)
        refreshAssistantNotifications(reset: true)
        refreshPageVisibility()
        #if canImport(PersonaNavigationSchedules)
        syncNavigationBinding(refresh: true)
        #endif
        #endif
        followScope()
        // The avatar is the new hub's from now, before its list is read below: a card tapped meanwhile goes to it.
        let avatarHub = api
        personas.switchHub(avatarHub)
        let avatarRequest = avatarHub.flatMap { personas.mark(for: $0) }
        let newChat = assistantNewChat
        Task {
            await refreshAssistant()
            if let avatarRequest { await personas.refresh(avatarHub, since: avatarRequest) }
            selectAssistantMain(after: newChat)
        }
        applyPersonaPalette()
    }

    /// The Persona page shows another manager (`selectAssistantManager`, or the one it showed left the roster): its
    /// settings, main conversation, conversations and readiness give way to that manager's, as `hubChanged` does for a
    /// group; what was read of it in this run shows until the hub answers.
    /// `switched`: the current assistant itself changed (not a re-read of the same one: back online, the default moving
    /// under a pick). Then a conversation on screen that another manager has gives way to the current one's main
    /// conversation (one not listed yet stays; the health space's is the default's and stays), and the pushed pages close
    /// (`assistantSwitches`). Another assistant's conversation opened from a notification stays through a re-read.
    func assistantManagerChanged(switched: Bool = true) {
        if switched {
            collaborationRolesAppliedSequence = beginAssistantSettingsRead()
            setCollaborationRolesManager(nil)
        }
        assistantLauncherCache = [:]
        assistantStarterCache.clear()
        assistantLauncherRequestRevision += 1
        assistantConfig = heldAssistant(hub?.group ?? "")
        // The tree is the default manager's: kept through a re-read of it, dropped for any other.
        if switched {
            assistantPageGeneration += 1
            directionsReadFor = []
        }
        if switched || !assistantShows(nil) {
            directionNames = [:]
            directionTree = nil // the other manager's; `refreshAssistant` below reads this one's
            directionTreeReadConversationHomes = false
            outsideDirections = [:]
            outsideDirectionFallback = [:]
            directionTreeLanded = directionTreeAsk // and a read already under way answers for the other one
            DirectionFilings.shared.forget() // moves out to the other manager
        }
        assistantConfigLoadFailed = false
        readiness.forget()
        relistAssistant()
        #if os(iOS)
        refreshStarred(reset: switched)
        refreshAssistantNotifications(reset: switched)
        #endif
        if switched {
            #if os(iOS)
            if usesPhoneChats { phoneChats.resume(phoneChatScope, in: self) }
            #endif
            if !usesPhoneChats, let a = assistantCurrent, let s = session(a), s.assistant, !s.inSpace, !assistantShows(s.manager) { assistantCurrent = assistantMain }
            assistantSwitches += 1
            // Another assistant's computers on the Agents list: it starts again, as for another computer or hub (#12514). The
            // rows it noted unseen stay noted: those still shown keep their place once read, even when the rows did not change.
            releaseAllSeen(keeping: shownThisVisit)
            // the "/" list offers the new assistant's saved prompts, never the one before's (#9436)
            SavedPromptStore.shared.forget()
            #if os(iOS)
            refreshSavedPromptPlacements()
            #endif
            SavedPromptStore.shared.reload()
            ConversationTopicsStore.shared.forget()
        }
        let newChat = assistantNewChat
        Task {
            await refreshAssistant()
            readinessChanged()
            selectAssistantMain(after: newChat)
        }
    }

    /// The Persona page's lists again, for the current assistant. Another assistant's conversation opened from elsewhere
    /// (a notification, the inbox) stays on screen: only switching assistants leaves it (`assistantManagerChanged`).
    func relistAssistant() {
        let lists = AssistantLists(allSessions, group: hub?.group ?? "", shown: assistantShown)
        if lists != assistantLists { assistantLists = lists }
        followScope()
    }

    /// The Persona settings held for group's page as it is now: its default manager's (kept in the snapshot), or what the
    /// manager it shows read in this run.
    func heldAssistant(_ group: String) -> APIClient.AssistantState? {
        guard let m = assistantPick(in: group) else { return assistantByGroup[group] }
        return assistantByManager[Self.managerKey(group, m)]
    }

    /// The health space's machine whichever manager the page shows: the default's assistant machine, whose list
    /// (`?space=health`) the space is (docs/assistant/managers.md "Clients").
    var healthMachineID: String {
        defaultAssistant.map(\.machineID).flatMap { $0.isEmpty ? nil : $0 } ?? hubMachineID
    }

    /// The default manager's Persona settings, whichever manager the page shows.
    var defaultAssistant: APIClient.AssistantState? {
        assistantManagerID == nil ? assistantConfig : assistantByGroup[hub?.group ?? ""]
    }

    /// The default manager's main conversation and open conversations, whichever manager the Persona page shows: what
    /// the hub's own settings the default answers for pick from (a channel's target).
    var defaultAssistantMain: SessionKey? {
        guard let st = defaultAssistant, let id = st.main, !id.isEmpty else { return nil }
        return SessionKey(group: hub?.group ?? "", machineID: st.machineID, sessionID: id)
    }
    var defaultAssistantConversations: [Session] {
        guard assistantManagerID != nil, let roster = managerRoster else { return assistantConversations }
        return AssistantLists(allSessions, group: hub?.group ?? "", shown: .init(roster: roster, manager: roster.defaultID)).open
    }

    // MARK: Badges


    /// Refreshes the shell's badges and the old-hub switcher's fallback.
    func countBadges() {
        let b = resolvedTabBadges()
        if b != badges { badges = b }
        let waiting = legacyWaitingAgentsByGroup()
        if waiting != assistantWaitingByGroup { assistantWaitingByGroup = waiting }
        if !watchingMutes { watchingMutes = true; watchMutes() }
    }

    // MARK: The current assistant's scope

    /// What follows the current assistant below the views, worked out again: the counts always (a roster read may have
    /// changed whose a thing is), the rest when the scope itself changed (another assistant, another hub, a roster that
    /// came or went): the dock's agents, the Agents list's query and the inbox's history, which are one assistant's.
    func followScope() {
        countBadges()
        let scope = assistantScope
        guard scope != followedScope else { return }
        followedScope = scope
        followNeedsYou()
        let going = DockAgent.going(scoped(allSessions))
        if going != goingAgents { goingAgents = going }
        InboxStore.shared.scopeChanged()
        if let group = hub?.group { Task { await sessionLists.rescope(group, model: self) } }
    }

    /// The hub's sessions in Needs You are read again: at most one read at a time, and one more a moment after it for
    /// what was asked meanwhile (a hub tells of every change of any session). Only with several assistants on a hub with
    /// bounded lists (`sessions_list`) while the app's list of it is a window (`paged`): then the app holds the pages
    /// it showed, and what it holds of an assistant it left is as it was then, so the switcher's counts would miss an
    /// agent, or keep one answered since. A complete copy of the list (a grouping, pins or mutes, a hub without the
    /// manager filter) has every assistant's sessions already, kept current: nothing is read for it. Nor by a roster
    /// the last launch kept, before the hub answers its own (`rostersKept`).
    func followNeedsYou() {
        guard let group = hub?.group, usesLegacySwitcherCounts(in: group), managerRosters[group]?.isMulti == true, !rostersKept.contains(group),
              features(group).contains("sessions_list"), sessionLists.lists[group]?.paged == true else {
            if needsYou != nil {
                needsYou = nil
                countBadges()
            }
            return
        }
        needsYouStale = true
        guard needsYouRead == nil else { return }
        needsYouRead = Task {
            while needsYouStale {
                needsYouStale = false
                await readNeedsYou()
                try? await Task.sleep(for: AppModel.needsYouPause)
            }
            needsYouRead = nil
        }
    }

    static let needsYouPause: Duration = .seconds(2)

    /// One read of the hub-level hub's sessions in Needs You; a failed one keeps the last.
    func readNeedsYou() async {
        guard let group = hub?.group, usesLegacySwitcherCounts(in: group),
              let api = api(group), let rows = try? await api.sessionsNeedingYou() else { return }
        guard group == hub?.group, usesLegacySwitcherCounts(in: group) else { return }
        needsYou = (group, rows)
        countBadges()
    }

    /// Muting an agent or a space takes its questions off the Agents badge (each group's hub keeps its own mutes); a task
    /// found quiet once the todo list comes takes them off too, and its agents off the Live Activity (#1731).
    func watchMutes() {
        withObservationTracking {
            for l in links { _ = l.pins.mutes }
            _ = TodoStore.shared.quiet
        } onChange: { [weak self] in
            Task { @MainActor in
                guard let self else { return }
                let quiet = TodoStore.shared.quiet
                self.countBadges()
                if quiet != self.appliedQuiet, self.links.contains(where: { $0.fleet != nil }) {
                    LiveActivityController.shared.apply(self.mergedFleet())
                }
                self.appliedQuiet = quiet
                self.watchMutes()
            }
        }
    }
}

/// Per-manager pending optimistic state for ordinary conversation pins and direction-to-pin conversions (#31269).
/// Keyed by `AppModel.conversationOrderScope` so mutations on one manager never leak onto another manager's view.
nonisolated struct ConversationPinsPending: Equatable, Sendable {
    struct Mutation: Equatable, Sendable {
        enum Kind: Equatable, Sendable {
            case pin(APIClient.AssistantState.ConversationPin)
            case unpin
            case endDirectionAndPin(APIClient.AssistantState.ConversationPin)
        }

        var token: Int
        var kind: Kind
    }

    private var nextToken = 0
    private var byScope: [String: [String: Mutation]] = [:]

    mutating func begin(_ kind: Mutation.Kind, id: String, in scope: String) -> Int {
        nextToken &+= 1
        let token = nextToken
        byScope[scope, default: [:]][id] = Mutation(token: token, kind: kind)
        return token
    }

    mutating func finish(id: String, token: Int, in scope: String) {
        guard byScope[scope]?[id]?.token == token else { return }
        byScope[scope]?[id] = nil
        if byScope[scope]?.isEmpty == true { byScope[scope] = nil }
    }

    mutating func clear(id: String, in scope: String) {
        byScope[scope]?[id] = nil
        if byScope[scope]?.isEmpty == true { byScope[scope] = nil }
    }

    mutating func clearAll(id: String) {
        for scope in Array(byScope.keys) {
            clear(id: id, in: scope)
        }
    }

    func isPending(_ id: String, in scope: String) -> Bool {
        byScope[scope]?[id] != nil
    }

    func effectiveLeaders(_ saved: [String], in scope: String) -> [String] {
        guard let pending = byScope[scope], !pending.isEmpty else { return saved }
        return saved.filter { id in
            guard let mutation = pending[id] else { return true }
            if case .endDirectionAndPin = mutation.kind { return false }
            return true
        }
    }

    func effectivePins(
        _ saved: [APIClient.AssistantState.ConversationPin],
        in scope: String,
        excluding excluded: Set<String>
    ) -> [APIClient.AssistantState.ConversationPin] {
        var out: [APIClient.AssistantState.ConversationPin] = []
        var seen = Set<String>()
        let pending = byScope[scope] ?? [:]
        let savedIDs = Set(saved.map(\.conversationId))
        let additions = pending.values
            .sorted { $0.token > $1.token }
            .compactMap { mutation -> APIClient.AssistantState.ConversationPin? in
                switch mutation.kind {
                case .pin(let pin), .endDirectionAndPin(let pin):
                    return savedIDs.contains(pin.conversationId) ? nil : pin
                case .unpin:
                    return nil
                }
            }
        for pin in additions {
            let id = pin.conversationId
            guard !id.isEmpty, !excluded.contains(id), seen.insert(id).inserted else { continue }
            out.append(pin)
        }
        for pin in saved {
            let id = pin.conversationId
            if case .unpin = pending[id]?.kind { continue }
            guard !id.isEmpty, !excluded.contains(id), seen.insert(id).inserted else { continue }
            out.append(pin)
        }
        return out
    }
}

/// Per-manager pending optimistic state for sidebar conversation groups and per-chat tag overrides (#45539).
/// Keyed by `AppModel.conversationOrderScope` so mutations on one manager never leak onto another manager's view.
nonisolated struct ConversationGroupsPending: Equatable, Sendable {
    struct Entry: Equatable, Sendable {
        var token: Int
        var groups: [ConversationGroup]?
        var sessionID: String
        var tags: [String]
    }

    private var nextToken = 0
    private var byScope: [String: [Entry]] = [:]

    mutating func begin(groups: [ConversationGroup]?, id: String, tags: [String], in scope: String) -> Int {
        nextToken &+= 1
        let token = nextToken
        byScope[scope, default: []].append(Entry(token: token, groups: groups, sessionID: id, tags: tags))
        return token
    }

    mutating func finish(token: Int, in scope: String) {
        guard var list = byScope[scope] else { return }
        list.removeAll { $0.token == token }
        byScope[scope] = list.isEmpty ? nil : list
    }

    mutating func clearAll(id: String) {
        for scope in Array(byScope.keys) {
            guard var list = byScope[scope] else { continue }
            list.removeAll { $0.sessionID == id }
            byScope[scope] = list.isEmpty ? nil : list
        }
    }

    func isPending(in scope: String) -> Bool {
        !(byScope[scope]?.isEmpty ?? true)
    }

    func effectiveGroups(_ saved: [ConversationGroup], in scope: String) -> [ConversationGroup] {
        guard let list = byScope[scope] else { return saved }
        for entry in list.reversed() {
            if let groups = entry.groups { return groups }
        }
        return saved
    }

    func effectiveTags(_ saved: [String]?, for sessionID: String, in scope: String) -> [String]? {
        guard let list = byScope[scope] else { return saved }
        for entry in list.reversed() where entry.sessionID == sessionID {
            return entry.tags.isEmpty ? nil : entry.tags
        }
        return saved
    }

    func effectiveSessions(_ sessions: [Session], in scope: String) -> [Session] {
        guard let list = byScope[scope], !list.isEmpty else { return sessions }
        var overrides: [String: [String]?] = [:]
        for entry in list {
            overrides[entry.sessionID] = entry.tags.isEmpty ? nil : entry.tags
        }
        return sessions.map { session in
            guard let nextTags = overrides[session.sessionID] else { return session }
            var copy = session
            copy.tags = nextTags
            return copy
        }
    }
}
