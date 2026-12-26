#if os(iOS)
import Foundation
import Observation
import PersonaModuleAPI
import PersonaWire

/// Kept on the authenticated link. Two visible windows on the same transcript share the write queue.
@Observable
final class ReactionSessions {
    private struct Reference {
        weak var value: MessageReactionStore?
    }
    @ObservationIgnored private var sessions: [ReactionScope: Reference] = [:]
    @ObservationIgnored private var loading: Task<Void, Never>?
    private var readOnlyPlacement: UIPlacementVisibility?
    private(set) var credential: ServerConfig?

    func syncActivePins(from previous: ServerConfig, to pin: HubTLSPin?, next: HubTLSPin?) {
        guard credential == previous else { return }
        var updated = previous
        updated.spkiPin = pin
        updated.spkiPinNext = next
        credential = updated
    }

    func open(_ scope: ReactionScope, hub: HubLink) -> MessageReactionStore? {
        sessions = sessions.filter { $0.value.value != nil }
        if let cached = sessions[scope]?.value { return cached }
        guard let path = try? MessageReactions.path(machine: scope.key.machineID, session: scope.key.sessionID) else { return nil }
        let store = MessageReactionStore(scope: scope, hub: hub, path: path)
        sessions[scope] = Reference(value: store)
        return store
    }

    func placement(_ hub: HubLink) -> UIPlacementVisibility {
        if hub.hello.readOnly { return credential == hub.config ? readOnlyPlacement ?? .hidden : .hidden }
        guard credential == hub.config else { return .hidden }
        let snapshot = hub.uiPlacements.projection(in: MessageFooterPlacement.region.id)
        return MessageFooterPlacement.react.visibility(in: snapshot)
    }

    func changed(machine: String, session: String, manager: String?, defaultID: String?, history: String?, revision: Int64?) {
        for (scope, ref) in sessions where scope.key.machineID == machine && scope.key.sessionID == session &&
            MessageReactions.matches(manager: scope.manager, event: manager, defaultID: defaultID) {
            ref.value?.invalidate(history: history, revision: revision)
        }
    }

    func reconnect(_ hub: HubLink) {
        for ref in sessions.values { ref.value?.invalidate() }
        refreshPlacement(hub)
    }

    private struct Document: Decodable, Sendable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
    }

    // A read-only hello deliberately omits the editable owner. Project just the footer from the
    // public snapshot, without creating an editor or making other actions available.
    func refreshPlacement(_ hub: HubLink) {
        loading?.cancel()
        if credential != hub.config || !hub.hello.readOnly { readOnlyPlacement = nil }
        credential = hub.config
        let hello = UIPlacementHello(features: hub.hello.features, owner: nil)
        guard hub.hello.readOnly, hello.advertisesPlacements, hub.features.contains(MessageReactions.feature) else { return }
        let api = hub.placementAPI
        loading = Task { [weak self] in
            do {
                let data = try await api.request("GET", UIPlacementHello.path, query: hello.publicView.map { ["view": $0] } ?? [:], followRedirects: false)
                let document = try JSON.decoder.decode(Document.self, from: data)
                guard !Task.isCancelled else { return }
                let projection = UIPlacementProjection(layout: document.layout, recommendation: document.recommendation,
                                                       scope: HubLink.placementScope, region: MessageFooterPlacement.region)
                self?.readOnlyPlacement = projection.visibility(of: MessageFooterPlacement.react.id)
            } catch let error as APIError where [401, 403, 404, 410].contains(error.status) {
                if !Task.isCancelled { self?.readOnlyPlacement = nil }
            } catch {
                // Retain the last authenticated projection across transport failures.
            }
        }
    }
}
#endif
