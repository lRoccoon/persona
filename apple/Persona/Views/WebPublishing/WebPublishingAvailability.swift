import Foundation
import Observation

/// Lightweight per-Hub capability probe for Web Publishing (`GET /api/v1/artifacts/config`).
/// Gates Settings, More, and Assistant sidebar entries without blocking first-frame launch.
@MainActor
@Observable
final class WebPublishingAvailability {
    enum State: Equatable {
        case unknown
        case unsupported
        case disabled
        case enabled(WebPublishing.Config)
    }

    static let shared = WebPublishingAvailability()

    private(set) var state: State = .unknown
    private(set) var group: String = ""

    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var inFlight: Task<Void, Never>?

    var isEnabled: Bool {
        if case .enabled = state { return true }
        return false
    }

    var config: WebPublishing.Config? {
        if case .enabled(let config) = state { return config }
        return nil
    }

    init() {}

    func reset() {
        generation += 1
        inFlight?.cancel()
        inFlight = nil
        group = ""
        state = .unknown
    }

    /// Updates state from an already-fetched Hub configuration (for example, when PublishedPagesView reloads).
    func adopt(config: WebPublishing.Config?, group: String) {
        generation += 1
        inFlight?.cancel()
        inFlight = nil
        self.group = group
        guard let config else {
            state = .unsupported
            return
        }
        state = config.enabled ? .enabled(config) : .disabled
    }

    @discardableResult
    func refresh(api: APIClient?, group: String) -> Task<Void, Never> {
        generation += 1
        let token = generation
        inFlight?.cancel()
        self.group = group

        guard let api, !api.config.isDemo else {
            state = .unsupported
            let empty = Task {}
            inFlight = nil
            return empty
        }

        let task = Task { [weak self] in
            let nextState: State
            do {
                if let cfg = try await api.artifactConfig() {
                    nextState = cfg.enabled ? .enabled(cfg) : .disabled
                } else {
                    nextState = .unsupported
                }
            } catch {
                // Keep non-404 transient failures conservative (hidden until a live config confirms enablement).
                nextState = .unsupported
            }
            guard let self, !Task.isCancelled, self.generation == token, self.group == group else { return }
            self.state = nextState
        }
        inFlight = task
        return task
    }
}
