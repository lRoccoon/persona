import Foundation
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit
import UserNotifications

extension AppModel {
    /// Saves the registry, unless it could not be read: writing then would replace the real one (or delete it, empty).
    func saveRegistry(_ r: HubRegistry) {
        #if DEBUG
        if let save = saveRegistryForTests {
            save(r)
            return
        }
        #endif
        HubStore.save(r, known: !registryUnreadable)
        syncExtensionSurfaces()
    }

    /// The keychain could not be read at launch: try again (the app came to the front, the phone was unlocked), and
    /// once it reads, start as a launch with it would have.
    func retryRegistry() {
        guard registryUnreadable, case .registry(let r) = readHubRegistry() else { return }
        #if os(iOS)
        defer { resumeNavigationEntry() }
        #endif
        registryUnreadable = false
        registry = r
        buildLinks()
        if registry.hubs.isEmpty, UserDefaults.standard.bool(forKey: Self.demoKey) {
            links = [makeLink("", .demo)] // Demo Mode, as a launch that could read would have opened it
            applyPersonaPalette()
        }
        guard isPaired else { return }
        restoreSaved()
        start()
        PushRegistrar.shared.registerIfPossible()
    }

    /// What `StreamingText` asks for, prepared off the main thread as events arrive.
    nonisolated static func prepare(_ event: ServerEvent) {
        switch event {
        // The block being written (the finished ones are memoized as they finish).
        case .delta(_, let text): _ = StreamTail.content(StreamChunks.split(AssistantCardText.replacingCards(text)).tail)
        case .interaction(let interaction):
            if let plan = interaction.plan { _ = MarkdownMemo.content(plan) }
        default: break
        }
    }

    /// Remember both an explicit pick and the fallback when a group's last pairing is removed. A later launch may
    /// need that choice before protected pairing data is readable.
    func rememberHubGroup(_ group: String) {
        guard hubGroup != group else { return }
        hubGroup = group
        hubSelectionDefaults.set(group, forKey: Self.hubGroupKey)
    }

    /// One link per group of the registry, keeping the ones that are already there (their sockets stay open).
    func buildLinks() {
        let wanted = registry.groups
        var out: [HubLink] = []
        for g in wanted {
            guard let primary = registry.primary(g) else { continue }
            let link: HubLink
            if let had = links.first(where: { $0.group == g && !$0.isDemo }) {
                // A replacement pairing can reuse the group. A known device-token upgrade keeps the account.
                let previous = DeviceCredentialTrade.current(had.fallback, traded: tradedTokens)
                if previous.token != primary.config.token {
                    had.assistantModelPanels = AssistantModelPanelStore()
                    had.sidebarTotals = AssistantSidebarTotals()
                }
                had.fallback = primary.config
                link = had
            } else {
                link = makeLink(g, primary.config)
            }
            #if os(iOS)
            link.updateQuestionReadPairings(registry.members(g))
            #endif
            out.append(link)
        }
        for gone in links where !out.contains(where: { $0 === gone }) {
            gone.stopRouteRechecks()
            gone.live.disconnect()
        }
        links = out
        for link in links where !link.isDemo { link.live.route = routePicker(link.group) }
        arrangeAddresses()
        if link(hubGroup) == nil, let first = links.first { rememberHubGroup(first.group) }
        syncCountsPairings()
        applyPersonaPalette()
        relabelMachines()
        syncExtensionSurfaces()
        #if os(iOS)
        if usesPhoneChats, let old = phoneChats.scope, let next = phoneChatScope,
           old.group == next.group, old.account != next.account {
            phoneChats.changedPairing(from: old, to: next, in: self)
            phoneChats.resume(next, in: self)
        }
        pageVisibility.follow(hub?.group, link: hub.map(ObjectIdentifier.init))
        #if canImport(PersonaNavigationSchedules)
        syncNavigationBinding()
        #endif
        #endif
    }


    #if DEBUG
    /// The hub link as each open chat saw it, in DEBUG and UI test builds (`ChatTrace`, #25684): `group`'s socket state, or
    /// `line`, written into its subscribed chats (every group's for a nil group). A UI run once stayed on the loading
    /// skeleton with Connecting… though the hub had answered the first page and the socket had subscribed, and nothing on
    /// the device said which way it went.
    func traceLink(_ group: String?, line: String? = nil) {
        let text: String
        if let line {
            text = line
        } else if let group, let live = link(group)?.live {
            text = "link \(ChatTrace.linkState(live.state)) stalled=\(live.stalled ? 1 : 0) grace=\(live.inGrace ? 1 : 0)"
        } else {
            return
        }
        for key in subscribers.keys where group == nil || key.group == group { ChatTrace.shared.note(key, text) }
    }
    #endif

    func makeLink(_ group: String, _ config: ServerConfig) -> HubLink {
        let pins = PinsStore(deps: .init(api: { [weak self] in self?.api(group) }, report: { [weak self] in self?.show($0) },
                                         suffix: group))
        let folder = stateFolder
        let cacheKey = AgentsDisplayStore.cacheName(group)
        let agentsDisplay: AgentsDisplayStore
        if config.isDemo {
            agentsDisplay = AgentsDisplayStore(deps: .init(api: { nil }))
        } else {
            agentsDisplay = AgentsDisplayStore(deps: .init(
                api: { [weak self] in self?.api(group) },
                loadCache: { StateCache.load(cacheKey, as: AgentsDisplayStore.Cached.self, in: folder) },
                saveCache: { value in
                    if let value {
                        StateCache.save(cacheKey, value, in: folder)
                    } else {
                        StateCache.remove(cacheKey, in: folder)
                    }
                }
            ))
        }
        agentsDisplay.onChange = { [weak self] in self?.syncHerdrTabNameGroups() }
        let link = HubLink(group: group, config: config, pins: pins, agentsDisplay: agentsDisplay)
        // Task/module route gating uses each Manager's own roster capability once this group's roster is read; a kept
        // roster from the last launch does not name requests yet, and another hub's freshness never stands in for it.
        link.managerRoster = { [weak self] in
            guard let self, self.rosterAnswered(for: group), let roster = self.managerRosters[group] else { return nil }
            return roster
        }
        link.healthRelayDeviceID = { [weak self, weak link] in
            guard let self, let link else { return nil }
            let peers = self.registry.hubs.filter { $0.group == group }
            let on = link.config
            return (peers.first { $0.config == on }
                ?? peers.first { !($0.hubID?.isEmpty ?? true) && $0.hubID == link.hello.hubID }
                ?? self.registry.primary(group))?.deviceID
        }
        link.live.onEvent = { [weak self, weak link] ev in
            guard let self, let link, self.link(group) === link else { return }
            self.handle(ev.stamped(group), group: group)
        }
        #if os(iOS)
        link.live.usesCountsView = true
        if config.isDemo {
            navigationCounts.forgetDemo()
        } else {
            link.live.prepareConnection = { [weak self] config in
                await self?.prepareNavigationCounts(config, group: group)
            }
        }
        #endif
        link.live.prepareEvent = { Self.prepare($0) }
        link.live.onConnected = { [weak self] in self?.didConnect(group) }
        link.live.onChange = { [weak self, weak link] in
            if let link, link.live.state != .connected,
               link.live.state != .connecting || link.refreshSidebarOnConnect {
                link.sidebarTotals = AssistantSidebarTotals()
                link.refreshSidebarOnConnect = true
            }
            self?.connection.update()
            self?.socketChanged(group)
            self?.link(group)?.refreshHealthRelay()
            #if DEBUG
            self?.traceLink(group)
            #endif
        }
        link.live.onAttempt = { [weak self] config, outcome, since in self?.socketTried(group, config, outcome, since: since) }
        link.live.onRetry = { [weak link] in link?.routeBackoff.clear() } // the person's Retry: no address waits (#41143)
        link.live.credential = { [weak self] config in DeviceCredentialTrade.current(config, traded: self?.tradedTokens ?? [:]) }
        #if DEBUG
        if let hooks = linkHooksForTests {
            link.transportForTests = hooks.transport
            link.live.makeLocalForTests = hooks.socket
        }
        #endif
        return link
    }

    #if DEBUG
    /// `-pairURL` (and `-pairURL2`, `-pairURL3`: more hubs, for the multi-hub screenshots and tests): the hubs the
    /// simulator runs with. Hubs already paired with the same address and credential keep their group and ids.
    func adopt(_ configs: [ServerConfig]) {
        var r = HubRegistry()
        for cfg in configs {
            if let had = registry.hubs.first(where: { $0.config.url == cfg.url && $0.config.token == cfg.token }) {
                r.hubs.append(had)
            } else {
                var hub = PairedHub(config: cfg)
                hub.group = r.newGroupID()
                r.hubs.append(hub)
            }
        }
        r.groupNames = registry.groupNames
        // `-seedSSHTunnel <base64 of the SSHRoute JSON>`: the first hub's SSH tunnel (end-to-end runs, screenshots;
        // docs/operations/network.md). Base64: a launch argument that looks like a dictionary is read as a property list.
        if let s = UserDefaults.standard.string(forKey: "seedSSHTunnel"), !r.hubs.isEmpty, let json = Data(base64Encoded: s),
           let route = try? JSONDecoder().decode(SSHRoute.self, from: json) { r.hubs[0].ssh = route }
        // `-seedLocalProxy <base64 of the LocalProxyRoute JSON>`: the first hub's local proxy, the same way.
        if let s = UserDefaults.standard.string(forKey: "seedLocalProxy"), !r.hubs.isEmpty, let json = Data(base64Encoded: s),
           let route = try? JSONDecoder().decode(LocalProxyRoute.self, from: json) { r.hubs[0].localProxy = route }
        // `-seedCloudflareAccess <client id>:<client secret>`: the first hub's Cloudflare Access token (MOCK_CF_ACCESS,
        // docs/operations/testing.md); "-" clears it.
        if let s = UserDefaults.standard.string(forKey: "seedCloudflareAccess"), !r.hubs.isEmpty {
            let parts = s.split(separator: ":", maxSplits: 1).map(String.init)
            r.hubs[0].config.access = parts.count == 2 ? HubAccess(clientID: parts[0], clientSecret: parts[1]) : nil
        }
        // `-seedHubAddresses <base64 of a [HubAddress] JSON>`: the first hub's added addresses (screenshots, #4670).
        if let s = UserDefaults.standard.string(forKey: "seedHubAddresses"), !r.hubs.isEmpty, let json = Data(base64Encoded: s),
           let list = try? JSONDecoder().decode([HubAddress].self, from: json) { r.hubs[0].addresses = list.isEmpty ? nil : list }
        registry = HubGrouping.regroup(r)
        saveRegistry(registry)
        buildLinks()
        if machines.isEmpty { restoreSnapshot() }
    }
    #endif

    func start() {
        guard isPaired else { return }
        #if os(iOS)
        if usesPhoneChats { phoneChats.resume(phoneChatScope, in: self) }
        #endif
        for link in links {
            // Launched in the background (a push, a file from the watch): the socket waits for the app to open.
            link.live.suspended = UIApplication.shared.applicationState == .background
            link.live.connect(link.fallback)
        }
        if isDemo { return } // no watch, no device credentials: nothing to talk to
        pushWatchConfigs()
        Task { await upgradeCredentials() }
    }

    func pairingClient(for config: ServerConfig, sameOriginOnly: Bool = false) -> APIClient {
        #if DEBUG
        if let make = pairingClientForTests { return make(config) }
        #endif
        return APIClient(config: config, pairing: sameOriginOnly)
    }

    /// Adds a hub (scanned / pasted pairing link). Another group's hub, or a hub already paired again, joins what is
    /// there; any other hub starts a group of its own beside the others (docs/protocol/multi-hub.md「What the user sees」). The other
    /// groups keep everything.
    /// `ssh`: the SSH tunnel set up on the pairing page (docs/operations/network.md「Connecting to hub through SSH」): pairing goes through it
    /// when the address does not answer (or always, with Always Use SSH), and the hub keeps it.
    func pair(_ new: ServerConfig, ssh: SSHRoute? = nil, deviceID: String? = nil) async throws {
        try await pairLegacy(new, ssh: ssh, deviceID: deviceID)
    }

    /// Probes links with alternates or relays before using the pairing token. A supplied hub id must match
    /// both the route's health identity and the authenticated hello.
    func pair(_ link: PairingLink, ssh: SSHRoute? = nil, deviceID: String? = nil) async throws {
        guard link.usesMultiAddressPairing else {
            try await pairLegacy(link.pairingPrimary, ssh: ssh, deviceID: deviceID)
            return
        }
        try await pairAcrossAddresses(link, ssh: ssh, deviceID: deviceID)
    }

    func pairLegacy(_ new: ServerConfig, ssh: SSHRoute? = nil, deviceID: String? = nil) async throws {
        try refusePairingWhileSigningOut()
        retryRegistry()
        // Unknown pairings would be written over (the keychain is not readable before the first unlock).
        guard !registryUnreadable else { throw APIError(status: 0, message: String(localized: "Can't read your saved pairings right now. Unlock your phone and try again.")) }
        let tunnels = SSHTunnels.shared
        // Paired again: the tunnel it has, unless the pairing page set one.
        let ssh = ssh ?? registry.hubs.first { $0.config.url == new.url }?.ssh
        // And its Cloudflare Access token, unless the pairing page set one (a link opened from the camera has none).
        var new = new
        let previous = registry.hubs.lazy.flatMap(\.configs).first { HubAddressInput.key($0.url) == HubAddressInput.key(new.url) }
        new.access = new.access ?? previous?.access
        if let pin = new.spkiPin {
            new.spkiPinNext = new.spkiPinNext ?? (pin == previous?.spkiPin ? previous?.spkiPinNext : nil)
        } else {
            new.spkiPin = previous?.spkiPin
            new.spkiPinNext = previous?.spkiPinNext
        }
        if let ssh, ssh.isUsable {
            let direct = ssh.always ? false : await HubRoute.healthProbe(.init(config: new))
            if !direct { try await tunnels.open(SSHTunnels.pairingID, route: ssh, hub: new.url) }
        }
        let client = pairingClient(for: new)
        let pairedMachines: [Machine]
        do {
            pairedMachines = try await client.machines()
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }
        let identity = try? await client.identity()
        do {
            try refusePairingWhileSigningOut() // one may have started while the hub answered
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }
        if isDemo { leaveDemo() } // a real hub ends Demo Mode
        var r = registry
        let group: String
        let same = r.hubs.firstIndex { h in
            if let id = identity?.hubID, !id.isEmpty, let had = h.hubID { return had == id }
            return h.configs.contains { HubAddressInput.key($0.url) == HubAddressInput.key(new.url) }
        }
        var replacedPrevious: (device: String?, watch: String?, hubID: String?, url: URL)?
        if let i = same, DeviceCredentialTrade.keepsDevice(r.hubs[i], pairing: new, traded: tradedTokens) {
            // The same pairing link again (scanned twice, opened from the camera as well): it was traded for this
            // device's own token already. Writing it back would leave the app on a token the hub drops in minutes.
            if let ssh { r.hubs[i].ssh = ssh }
            if HubAddressInput.key(r.hubs[i].config.url) == HubAddressInput.key(new.url) {
                r.hubs[i].config.access = new.access
                r.hubs[i].config.spkiPin = new.spkiPin
                r.hubs[i].config.spkiPinNext = new.spkiPinNext
            }
            group = r.hubs[i].group
            tunnels.adopt(SSHTunnels.pairingID, as: r.hubs[i].id)
        } else if let i = same {
            // The same hub paired again (a new pairing link): remember the prior credentials so upgradeCredentials
            // sends them in `replaces`, even for pairings created before PreviousDeviceCredentials existed.
            replacedPrevious = (r.hubs[i].deviceID, r.hubs[i].watchDeviceID, r.hubs[i].hubID ?? identity?.hubID, r.hubs[i].config.url)
            r.hubs[i].config = new
            if r.hubs[i].addresses != nil { r.hubs[i].mergePairingAddresses([]) }
            r.hubs[i].deviceID = deviceID
            r.hubs[i].tradedPairing = nil
            r.hubs[i].watch = nil
            r.hubs[i].watchDeviceID = nil
            if let ssh { r.hubs[i].ssh = ssh }
            group = r.hubs[i].group
            tunnels.adopt(SSHTunnels.pairingID, as: r.hubs[i].id)
        } else {
            var hub = PairedHub(config: new, hubID: identity?.hubID, hubName: identity?.hubName)
            hub.deviceID = deviceID
            hub.ssh = ssh
            tunnels.adopt(SSHTunnels.pairingID, as: hub.id)
            // Listed in a group's mesh already: it joins that group (shown once, not as a group of its own).
            hub.group = identity?.hubID.flatMap { r.group(hubID: $0) } ?? r.newGroupID()
            r.hubs.append(hub)
            group = hub.group
        }
        let fresh = link(group) == nil
        registry = r
        saveRegistry(r)
        buildLinks()
        if fresh {
            replaceMachines(group, pairedMachines.map { var m = $0; m.group = group; return m })
            // The engine step only when the hub reports engines (an older hub cannot save one; the step must not trap).
            pairingEngineMachine = EngineSelectionModel.pairingMachine(pairedMachines).flatMap { $0.engines.isEmpty ? nil : MachineRef(group: group, id: $0.id) }
            checklistPending = !isDemo
        }
        if links.count == 1 { hubGroup = group }
        guard let link = link(group) else { return }
        link.live.disconnect()
        #if os(iOS)
        if group == hub?.group {
            refreshStarred(reset: true)
            refreshAssistantNotifications(reset: true)
        }
        #endif
        link.live.connect(registry.primary(group)?.config ?? new)
        pushWatchConfigs()
        PushRegistrar.shared.registerIfPossible()
        #if DEBUG
        if saveRegistryForTests != nil { return }
        #endif
        Task {
            if let prev = replacedPrevious {
                await Task.detached {
                    if let d = prev.device { PreviousDeviceCredentials.record(d, slot: .device, hubID: prev.hubID, url: prev.url) }
                    if let w = prev.watch { PreviousDeviceCredentials.record(w, slot: .watch, hubID: prev.hubID, url: prev.url) }
                }.value
            }
            await upgradeCredentials()
        }
    }

    func pairAcrossAddresses(_ link: PairingLink, ssh: SSHRoute?, deviceID: String?) async throws {
        try refusePairingWhileSigningOut()
        retryRegistry()
        guard !registryUnreadable else { throw APIError(status: 0, message: String(localized: "Can't read your saved pairings right now. Unlock your phone and try again.")) }
        let tunnels = SSHTunnels.shared
        func existingIndex(in registry: HubRegistry, hubID: String?, urls: [URL]) -> Int? {
            if let hubID, let match = registry.hubs.firstIndex(where: { $0.hubID == hubID }) { return match }
            let keys = Set(urls.compactMap(HubAddressInput.key))
            return registry.hubs.firstIndex { hub in
                if hubID != nil, hub.hubID?.isEmpty == false { return false }
                return hub.configs.contains { HubAddressInput.key($0.url).map(keys.contains) == true }
            }
        }
        let knownHub = existingIndex(in: registry, hubID: link.hubID, urls: [link.config.url]).map { registry.hubs[$0] }
        let ssh = ssh ?? knownHub?.ssh
        let knownConfigs = knownHub?.configs ?? []
        let candidates = link.pairingCandidates().map { candidate in
            var candidate = candidate
            let saved = knownConfigs.first { HubAddressInput.key($0.url) == HubAddressInput.key(candidate.url) }
            candidate.config.access = candidate.config.access ?? saved?.access
            if let pin = candidate.config.spkiPin {
                candidate.config.spkiPinNext = candidate.config.spkiPinNext ?? (pin == saved?.spkiPin ? saved?.spkiPinNext : nil)
            } else {
                candidate.config.spkiPin = saved?.spkiPin
                candidate.config.spkiPinNext = saved?.spkiPinNext
            }
            return candidate
        }
        let primaryConfig = candidates[0].config

        let inspectOverride: HubRoute.Inspect?
        let fetchHello: @Sendable (ServerConfig) async throws -> HubHello
        let isolatedKeychain: Bool
        #if DEBUG
        inspectOverride = pairingInspectForTests
        fetchHello = pairingHelloForTests ?? { try await LiveConnection.fetchHello($0) }
        isolatedKeychain = saveRegistryForTests != nil
        #else
        inspectOverride = nil
        fetchHello = { try await LiveConnection.fetchHello($0) }
        isolatedKeychain = false
        #endif
        let inspectDirect: HubRoute.Inspect = inspectOverride ?? { await HubRoute.healthInspect($0, direct: true) }
        let inspectTunneled: HubRoute.Inspect = inspectOverride ?? { await HubRoute.healthInspect($0, direct: false) }

        var winner: HubRoute.Candidate?
        var winnerIdentity: HubRoute.HealthIdentity?
        var tried: [HubRoute.Tried] = []
        if let ssh, ssh.isUsable, ssh.always {
            try await tunnels.open(SSHTunnels.pairingID, route: ssh, hub: primaryConfig.url)
            let first = candidates[0]
            let res = await inspectTunneled(first)
            tried = [.init(candidate: first, outcome: res.outcome, at: Date())]
            if res.outcome == .answers {
                winner = first
                winnerIdentity = res.identity
            }
        } else {
            let probe = await HubRoute.probePairing(candidates, inspect: inspectDirect)
            winner = probe.winner
            winnerIdentity = probe.identity
            tried = probe.tried
            if winner == nil, let ssh, ssh.isUsable {
                try await tunnels.open(SSHTunnels.pairingID, route: ssh, hub: primaryConfig.url)
                let first = candidates[0]
                let res = await inspectTunneled(first)
                tried.append(.init(candidate: first, outcome: res.outcome, at: Date()))
                if res.outcome == .answers {
                    winner = first
                    winnerIdentity = res.identity
                }
            }
        }
        guard let winner else {
            tunnels.close(SSHTunnels.pairingID)
            let worst = HubOutcome.worst(tried.map(\.outcome))
            throw PairProbeError(outcome: worst == .unknown ? .unreachable : worst)
        }

        let expectedHubID = link.hubID ?? winnerIdentity?.hubID
        let viaMember = link.usesViaPairing && (winnerIdentity.map {
            $0.hubID != expectedHubID && $0.centerHubID == expectedHubID
        } ?? !winner.center)
        let directURLs = viaMember ? [primaryConfig.url] : [primaryConfig.url, winner.url]
        let existingHub = existingIndex(in: registry, hubID: expectedHubID, urls: directURLs).map { registry.hubs[$0] }
        let keepsExistingDevice = existingHub.map {
            DeviceCredentialTrade.keepsDevice($0, pairing: primaryConfig, traded: tradedTokens)
        } ?? false

        var activeToken: String
        var resolvedDeviceID = deviceID
        var tradedPairingHash: String?
        var didTradeToken = false
        if keepsExistingDevice, let existingHub {
            activeToken = existingHub.config.token
            resolvedDeviceID = existingHub.deviceID
            tradedPairingHash = existingHub.tradedPairing
        } else if deviceID != nil {
            activeToken = primaryConfig.token
        } else {
            let priorFromRegistry = existingHub?.deviceID
            let primaryURL = primaryConfig.url
            let priorStored: String? = isolatedKeychain ? nil : await Task.detached {
                PreviousDeviceCredentials.lookup(.device, hubID: expectedHubID, url: primaryURL)
            }.value
            let replaces = priorFromRegistry ?? priorStored
            do {
                let t = try await pairingClient(for: winner.config, sameOriginOnly: true).createToken(
                    name: UIDevice.current.name,
                    kind: Self.credentialKind,
                    replaces: replaces
                )
                guard t.role == "full", !t.id.isEmpty, !t.token.isEmpty else {
                    tunnels.close(SSHTunnels.pairingID)
                    throw URLError(.cannotParseResponse)
                }
                activeToken = t.token
                resolvedDeviceID = t.id
                tradedPairingHash = DeviceCredentialTrade.fingerprint(primaryConfig.token)
                didTradeToken = true
            } catch let apiError as APIError where apiError.status == 404 {
                activeToken = primaryConfig.token
            } catch {
                tunnels.close(SSHTunnels.pairingID)
                throw error
            }
        }

        var activeConfig = winner.config
        activeConfig.token = activeToken
        let hello: HubHello
        do {
            hello = try await fetchHello(activeConfig)
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }
        if let expectedHubID, hello.hubID != expectedHubID {
            tunnels.close(SSHTunnels.pairingID)
            throw PairProbeError(outcome: .notYourHub)
        }

        let pairedMachines: [Machine]
        do {
            pairedMachines = try await pairingClient(for: activeConfig, sameOriginOnly: true).machines()
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }
        do {
            try refusePairingWhileSigningOut()
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }

        if isDemo { leaveDemo() }
        let savedHubID = expectedHubID ?? hello.hubID
        var savedConfig = viaMember ? primaryConfig : activeConfig
        savedConfig.token = activeToken
        let savedURL = savedConfig.url
        let trimmedHelloName = hello.hubName?.trimmingCharacters(in: .whitespacesAndNewlines)
        let savedHubName = (trimmedHelloName?.isEmpty == false ? trimmedHelloName : nil)
            ?? (!viaMember ? winnerIdentity?.hubName : nil)
        let savedMesh: [MeshHub]? = if viaMember, let expectedHubID {
            HubRoute.meshWithMember(
                hello.mesh,
                centerID: expectedHubID,
                centerName: savedHubName,
                memberID: winnerIdentity?.hubID,
                memberName: winnerIdentity?.hubName,
                memberURL: winner.config.url,
                memberTLSPort: winner.config.spkiPin != nil ? winner.config.url.port : nil,
                memberFP: winner.config.spkiPin?.base64URL,
                memberFPNext: winner.config.spkiPinNext?.base64URL
            )
        } else {
            hello.mesh
        }
        if didTradeToken {
            tradedTokens[primaryConfig.token] = activeToken
        }

        var r = registry
        let group: String
        let same = existingIndex(in: r, hubID: savedHubID, urls: directURLs)
        let pairedIndex: Int
        var replacedPrevious: (device: String?, watch: String?, hubID: String?, url: URL)?
        if let i = same, keepsExistingDevice {
            pairedIndex = i
            if let ssh { r.hubs[i].ssh = ssh }
            if let direct = candidates.first(where: {
                $0.center && HubAddressInput.key($0.url) == HubAddressInput.key(r.hubs[i].config.url)
            }) {
                r.hubs[i].config.access = direct.config.access ?? r.hubs[i].config.access
                if let pin = direct.config.spkiPin {
                    r.hubs[i].config.spkiPin = pin
                    r.hubs[i].config.spkiPinNext = direct.config.spkiPinNext
                }
            }
            r.hubs[i].hubID = savedHubID
            if let savedHubName { r.hubs[i].hubName = savedHubName }
            if let savedMesh { r.hubs[i].mesh = savedMesh }
            group = r.hubs[i].group
            tunnels.adopt(SSHTunnels.pairingID, as: r.hubs[i].id)
        } else if let i = same {
            pairedIndex = i
            replacedPrevious = (didTradeToken ? nil : r.hubs[i].deviceID, r.hubs[i].watchDeviceID, r.hubs[i].hubID ?? savedHubID, r.hubs[i].config.url)
            r.hubs[i].config = savedConfig
            r.hubs[i].hubID = savedHubID
            if let savedHubName { r.hubs[i].hubName = savedHubName }
            r.hubs[i].deviceID = resolvedDeviceID
            r.hubs[i].tradedPairing = tradedPairingHash
            r.hubs[i].watch = nil
            r.hubs[i].watchDeviceID = nil
            if let savedMesh { r.hubs[i].mesh = savedMesh }
            if let ssh { r.hubs[i].ssh = ssh }
            group = r.hubs[i].group
            tunnels.adopt(SSHTunnels.pairingID, as: r.hubs[i].id)
        } else {
            pairedIndex = r.hubs.count
            var hub = PairedHub(config: savedConfig, hubID: savedHubID, hubName: savedHubName,
                                deviceID: resolvedDeviceID, mesh: savedMesh)
            hub.tradedPairing = tradedPairingHash
            hub.ssh = ssh
            tunnels.adopt(SSHTunnels.pairingID, as: hub.id)
            hub.group = savedHubID.flatMap { r.group(hubID: $0) } ?? r.newGroupID()
            r.hubs.append(hub)
            group = hub.group
        }

        r.hubs[pairedIndex].mergePairingAddresses(candidates.filter(\.center).map(\.config))
        let fresh = self.link(group) == nil
        registry = r
        saveRegistry(r)
        buildLinks()
        if fresh {
            replaceMachines(group, pairedMachines.map { var m = $0; m.group = group; return m })
            pairingEngineMachine = EngineSelectionModel.pairingMachine(pairedMachines).flatMap { $0.engines.isEmpty ? nil : MachineRef(group: group, id: $0.id) }
            checklistPending = !isDemo
        }
        if links.count == 1 { hubGroup = group }
        guard let hubLink = self.link(group) else { return }
        hubLink.live.disconnect()
        #if os(iOS)
        if group == hub?.group {
            refreshStarred(reset: true)
            refreshAssistantNotifications(reset: true)
        }
        #endif
        hubLink.live.connect(registry.primary(group)?.config ?? savedConfig)
        pushWatchConfigs()
        PushRegistrar.shared.registerIfPossible()
        let recordedDeviceID = didTradeToken ? resolvedDeviceID : nil
        if !isolatedKeychain {
            Task {
                if let recordedDeviceID {
                    await Task.detached {
                        PreviousDeviceCredentials.record(recordedDeviceID, slot: .device, hubID: savedHubID, url: savedURL)
                    }.value
                }
                if let prev = replacedPrevious {
                    await Task.detached {
                        if let d = prev.device { PreviousDeviceCredentials.record(d, slot: .device, hubID: prev.hubID, url: prev.url) }
                        if let w = prev.watch { PreviousDeviceCredentials.record(w, slot: .watch, hubID: prev.hubID, url: prev.url) }
                    }.value
                }
                await upgradeCredentials()
            }
        }
    }


    /// Demo Mode from the pairing page: every tab runs on DemoHub's made-up data, nothing is sent anywhere.
    func enterDemo() {
        guard !isPaired else { return }
        DemoHub.shared.reset()
        InboxStore.shared.forget()
        TodoStore.shared.forget()
        TasksStore.shared.forget()
        ConversationTopicsStore.shared.forget()
        WebPublishingAvailability.shared.reset()
        OutboundSendersCache.shared.reset()
        cancelAllItemsAutoRetries()
        forgetDemoChats()
        chats = [:]
        echoed = [:]
        assistantCurrent = DemoHub.shared.mainConversation // Persona opens on a conversation, not a blank new one
        UserDefaults.standard.set(true, forKey: Self.demoKey)
        let demo = makeLink("", .demo)
        links = [demo]
        hubGroup = ""
        applyPersonaPalette()
        machines = []
        sessionsByMachine = [:]
        sessionLists.forget()
        pendingSessions = [:] // a burst from the hub left before this
        interactionStore.interactions = [:]
        muteWhileDesktop = false
        selectedTab = .chats
        demo.live.connect(.demo)
        toast = Toast(String(localized: "Demo mode is on. All data is made up."))
    }

    #if DEBUG
    /// The sync scenarios (PersonaTests/Sync): this model talks to one made-up hub through the demo config's socket and
    /// requests, as Demo Mode does, whatever the simulator has paired.
    func connectOnly(_ config: ServerConfig) {
        for link in links { link.live.disconnect() }
        let link = makeLink("", config)
        links = [link]
        hubGroup = ""
        // Fixture frames replace the scenario inventory, not a paired app's restored snapshot.
        // Keep chat caches and the outbox: relaunch scenarios intentionally exercise their persistence.
        machines = []
        sessionsByMachine = [:]
        sessionLists.forget()
        pendingSessions = [:]
        interactionStore.interactions = [:]
        link.live.connect(config)
    }
    #endif

    /// Out of Demo Mode (Sign Out or pairing): what it showed goes with it.
    func leaveDemo() {
        if UserDefaults.standard.bool(forKey: Self.demoKey) {
            UserDefaults.standard.set(false, forKey: Self.demoKey)
        }
        for link in links { link.live.disconnect() }
        links = []
        applyPersonaPalette()
        InboxStore.shared.forget()
        TodoStore.shared.forget()
        TasksStore.shared.forget()
        ConversationTopicsStore.shared.forget()
        WebPublishingAvailability.shared.reset()
        OutboundSendersCache.shared.reset()
        cancelAllItemsAutoRetries()
        forgetDemoChats()
        chats = [:]
        echoed = [:]
        subscribers = [:]
        shown = []
        machines = []
        sessionsByMachine = [:]
        sessionLists.forget()
        pendingSessions = [:]
        interactionStore.interactions = [:]
        clearAllCells()
        terminalStreams.clearAll()
        // Pairing a real hub after Demo Mode must not reuse a same-scoped demo signature.
        lastAssistantLauncherSignature = nil
        lastAssistantLauncherInvalidation = nil
    }

    /// What the demo's conversations left behind: drafts, and cached chats (a new demo starts over).
    func forgetDemoChats() {
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.closeAll()
        #endif
        let demo = DemoHub.shared.sessionKeys
        drafts = drafts.filter { !demo.contains($0.key) }
        heldAttachments = heldAttachments.filter { !demo.contains($0.key) }
        starterDrafts = [:] // the demo's group is the empty one, as a hub's may be
        healthReports = [:]
        if let k = assistantCurrent, demo.contains(k) { assistantCurrent = nil }
        if let k = openChat, demo.contains(k) { openChat = nil }
        for key in demo {
            chats[key]?.stopCaching()
            AgentSync.stopDiskPull(key)
            ChatCache.queueRemoval(group: key.group, key: key, in: stateFolder)
        }
    }

    /// Sign Out of everything: every group, every hub (Settings › Disconnect with one group, a revoked credential of this device).
    func unpair() {
        assistantPageGeneration += 1
        directionsReadFor = []
        directionNames = [:]
        forgetSeen()
        updateHeldRetryReceipts { _ in [] }
        LarkChatOutbox.forget()
        TodoOutbox.forgetHubs(nil)
        // No hub left to answer: the open questions are denied, their results have nowhere to go.
        phoneConfirmations.denyAll()
        toolResults.forget(groups: Set(links.map(\.group)))
        // Where Hand to AI sent each source's items: ids on a hub that is gone (#2121).
        for group in Set(links.map(\.group)).union([hubGroup]) {
            InboxHandOffMemory.forget(group: group)
            ForwardMemory.forget(group: group) // and where forwards went (#3807)
            AgentsDisplayStore.forget(group: group, in: stateFolder)
            // And the lists saved for it (#28380): the next hub paired takes the first group again, and Demo Mode is in it
            // too; either would show the forgotten hub's machines, Agents and cards at its next launch. In write order
            // (#28517): a save already queued goes first (`saveSnapshot`), and one still waiting in its throttle finds
            // the app unpaired and writes nothing.
            StateCache.removeInWriteOrder(Self.snapshotName(group), in: stateFolder)
        }
        LarkDrafts.shared.forget()
        pairingEngineMachine = nil
        checklistPending = false
        readiness.forget()
        if isDemo { leaveDemo() }
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.closeAll()
        #endif
        for link in links {
            link.stopHealthRelay(notifyHub: false, forgetConsent: true)
            link.live.disconnect()
        }
        closeAllTunnels() // no hub left to route through a tunnel (also drops HubTransport's routes)
        PortForwarder.shared.closeAll() // no hub left for a forwarded port to reach
        LoopbackCertificateTrustStore.shared.reset()
        LiveActivityController.shared.endAll() // its buttons would talk to a hub we no longer know
        // No key may open a push any more: the notification extension tries every key left (PushCrypto.allKeys).
        for g in Set(registry.groups).union(PushCrypto.allKeys().map(\.group)) { PushCrypto.removeKey(group: g) }
        links = []
        registry = HubRegistry()
        syncCountsPairings()
        // The assistant roster and the picked assistant are per-hub state too: forget them with the hub so a later
        // pairing on the default group cannot reuse the old hub's assistant offline (#42652).
        managerRosters = [:]
        rostersKept.removeAll()
        managerRosterUnsupported.removeAll()
        assistantPicks = [:]
        ManagerRosterStore.removeAll(folder: stateFolder)
        #if os(iOS)
        HealthBackgroundEligibility.shared.forgetAll()
        HealthOfflineCacheSync.shared.forgetAll()
        HealthSummaryObserver.shared.stop()
        HealthSampleWatcher.shared.start()
        Task { await HealthPendingRefreshStore.shared.clearAll() }
        workoutReports.forgetAll()
        keptTodos.forget()
        refreshStarred(reset: true)
        refreshAssistantNotifications(reset: true)
        #endif
        // A later pairing's first snapshot must invalidate even when it has the same assistant scope.
        lastAssistantLauncherSignature = nil
        lastAssistantLauncherInvalidation = nil
        saveRegistry(registry)
        // The watch drops the credential it holds only when told (#1870): an empty push, as `removeGroup` sends for one group.
        pushWatchConfigs()
        applyPersonaPalette()
        forgetDeviceCredentials()
        machines = []
        sessionsByMachine = [:]
        sessionLists.forget()
        pendingSessions = [:] // a burst from the hub left before this
        interactionStore.interactions = [:]
        muteWhileDesktop = false
        for chat in chats.values { chat.stopCaching() }
        cancelAllItemsAutoRetries()
        OutboundSendersCache.shared.reset()
        chats = [:]
        echoed = [:]
        subscribers = [:]
        shown = []
        clearAllCells()
        terminalStreams.clearAll()
        // What was picked for a next message goes with the hubs it was for (#2626), Health's reports too (#2836).
        heldAttachments = [:]
        starterDrafts = [:]
        healthReports = [:]
        saveOutbox()
    }

    /// The PUT response updates immediately; subsequent machines pushes remain authoritative.
    func applyMachine(_ machine: Machine) {
        guard let index = machines.firstIndex(where: { $0.ref == machine.ref }) else { return }
        var machine = machine
        machine.groupLabel = machines[index].groupLabel
        machines[index] = machine
    }

    /// With several groups every machine says which group it is in (`Machine.title`); with one, none does.
    func relabelMachines() {
        let multi = isMultiHub
        let relabeled = machines.map { m in
            var m = m
            m.groupLabel = multi ? groupName(m.group) : nil
            return m
        }
        if relabeled != machines { machines = relabeled }
    }


    /// One group's machines in the merged list (the other groups' stay where they are).
    func replaceMachines(_ group: String, _ list: [Machine]) {
        let label = isMultiHub ? groupName(group) : nil
        let list = list.map { m in
            var m = m
            m.group = group
            m.groupLabel = label
            return m
        }
        var merged: [Machine] = []
        for g in groupIDs {
            merged += g == group ? list : machines.filter { $0.group == g }
        }
        if !groupIDs.contains(group) { merged += list }
        if merged != machines { machines = merged }
    }


    // MARK: Loops

    /// Asks the agent to end its /loop: nothing outside claude can cancel a scheduled wakeup or its cron job,
    /// so the agent is told to (it wakes up for the message and stops scheduling).
    func stopLoop(_ key: SessionKey) {
        sendNow(key, text: "停止当前的 /loop：调用 ScheduleWakeup(stop: true) 结束循环（如果用 CronCreate 建过定时任务，用 CronDelete 删掉），" // i18n-ignore
            + "不要再安排下一次唤醒，回复一句「循环已停止」即可。") // i18n-ignore
    }

    /// Everything again from every group's hub (pull to refresh, coming back to the app).
    func refresh() async {
        guard let api else { return }
        Task { await loadPins() }
        Task { await loadAgentsDisplay() }
        // The assistant's settings too, once read: one changed on another device (Show Scheduled Task Chats, #8324)
        // shows here when the user comes back.
        if assistantConfig != nil { Task { await refreshAssistant() } }
        for link in links { scheduleManagerRosterRefresh(link.group) }
        for link in links { if let api = self.api(link.group) { Task { await TranslationSwitch.shared.read(api) } } }
        Task {
            let writes = muteWrites, saves = notifyPrefsWrites
            if let p = try? await api.notifyPrefs(device: PushRegistrar.deviceID) {
                if writes == muteWrites { muteWhileDesktop = p.muteWhileDesktop } // not over a switch made meanwhile
                #if DEBUG
                if Self.desktopSample != nil { muteWhileDesktop = true } // the demo hub's prefs say off
                #endif
                Translator.shared.syncPrefs(hubHas: p.translate)
                if saves == notifyPrefsWrites { LiveActivityController.shared.settings(p) }
            }
        }
        // Not after the prefs above: a hub-level hub out of reach held every group's fleet back by its timeout (#4705).
        Task { await loadFleets() }
        await withTaskGroup(of: Void.self) { tasks in
            for link in links { tasks.addTask { await self.refresh(link) } }
        }
    }

    /// Every group's fleet for the Live Activity (docs/protocol/multi-hub.md「Live Activities」), all at once: one hub out of reach held
    /// the others' agents off the island by its requests' timeouts (#4705). Applied as each answers.
    func loadFleets() async {
        let byGroup = Dictionary(links.map { ($0.group, $0) }, uniquingKeysWith: { a, _ in a })
        let apis = byGroup.mapValues(\.api)
        await HubFanOut.run(links.map(\.group), fetch: { g in try await apis[g]!.fleet() }) { g, result in
            guard case .success(let fleet) = result, let link = byGroup[g], self.link(g) === link else { return }
            link.fleet = fleet
            LiveActivityController.shared.apply(mergedFleet())
        }
    }

    /// Pairing and launch both reach hello. With list negotiation, the socket sends a hint in place of rows.
    func hydrateSessionListAfterHello(_ link: HubLink) {
        let page = sessionLists.lists[link.group]
        let paged = link.features.contains("sessions_list")
        if let page, page.loaded, !page.query.legacy, page.paged != paged {
            page.cancel()
            Task { await refresh(link, afterCurrent: true) }
        } else if paged, page == nil || (page?.loaded == false && page?.error != nil) {
            // Register the list before the first hint or the manager rescope can arrive.
            _ = sessionLists.list(link, model: self)
            Task { await refresh(link) }
        }
    }

    /// Hello and a foreground refresh share the same read of a group's snapshot.
    func refresh(_ link: HubLink, afterCurrent: Bool = false) async {
        await link.snapshotRefresh.refresh(afterCurrent: afterCurrent) {
            guard self.link(link.group) === link else { return }
            await self.readSnapshot(link)
        }
    }

    /// One group's machines, sessions and interactions.
    func readSnapshot(_ link: HubLink) async {
        let api = link.api, group = link.group
        let asked = Date.now
        let removalRevision = machineRemovalRevision[group]
        do {
            async let m = api.machines()
            let page = sessionLists.list(link, model: self)
            async let s: Void = page.refresh()
            async let i = api.interactions()
            let (machines, _, ixs) = try await (m, s, i)
            guard self.link(group) === link else { return } // removed meanwhile
            if removalRevision == machineRemovalRevision[group] { replaceMachines(group, machines) }
            // refresh() already reconciles the loaded paging window and its counts.
            replaceInteractions(group, ixs, askedAt: asked)
            link.live.ensureConnected()
        } catch {
            // The title says Waiting for Network / Connecting…; with several groups one unreachable is not an error to show.
            if !error.isOffline, !isMultiHub { show(error) }
        }
    }


}
