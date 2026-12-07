import Foundation
import Observation

/// Logic model for the `web_publish` confirmation card and draft review sheets.
/// Handles Hub config loading, strict preview origin validation, lifetime & auto-update choices,
/// and `409 draft_changed` / `409 revision_conflict` reload-and-reconfirm recovery.
@MainActor
@Observable
final class WebPublishConfirmModel {
    struct Deps {
        var api: @MainActor () -> APIClient?
        var appURL: @MainActor () -> URL?
    }

    enum Phase: Equatable {
        case pending
        case publishing
        case declining
        case reloading
        case published(WebPublishing.Artifact)
        case declined
        case settled(WebPublishing.Draft.Status)
    }

    enum PreviewAvailability: Equatable {
        case loadingConfig
        case disabled
        case unavailable
        case unsafeOrigin
        case ready(URL)
    }

    private(set) var payload: WebPublishing.ConfirmCardPayload
    private(set) var config: WebPublishing.Config?
    private(set) var configLoaded = false
    var selectedLifetime: WebPublishing.Lifetime
    var autoUpdate = false
    private(set) var phase: Phase = .pending
    private(set) var draftChangedNotice = false
    private(set) var errorMessage: String?

    @ObservationIgnored private var deps: Deps?

    var isBusy: Bool {
        switch phase {
        case .publishing, .declining, .reloading: return true
        default: return false
        }
    }

    var canAct: Bool {
        phase == .pending
    }

    var previewAvailability: PreviewAvailability {
        guard configLoaded else { return .loadingConfig }
        guard let config, config.enabled else { return .disabled }
        guard payload.hasRawPreviewURL else { return .unavailable }
        guard let appURL = deps?.appURL(),
              let valid = payload.validatedPreviewURL(config: config, appURL: appURL)
        else { return .unsafeOrigin }
        return .ready(valid)
    }

    var validatedPublishedURL: URL? {
        guard case .published(let artifact) = phase,
              let config,
              let appURL = deps?.appURL()
        else { return nil }
        return artifact.validatedURL(config: config, appURL: appURL)
    }

    var hasSecretWarnings: Bool {
        payload.warnings.contains { $0.kind == .secretSuspected }
    }

    init(payload: WebPublishing.ConfirmCardPayload, config: WebPublishing.Config? = nil, deps: Deps? = nil) {
        self.payload = payload
        self.config = config
        self.configLoaded = config != nil
        self.selectedLifetime = payload.normalizedLifetime
        self.deps = deps
    }

    func attach(deps: Deps) {
        self.deps = deps
    }

    func loadConfigIfNeeded() async {
        guard !configLoaded else { return }
        guard let api = deps?.api() else {
            configLoaded = true
            return
        }
        do {
            config = try await api.artifactConfig()
            configLoaded = true
        } catch {
            configLoaded = true
            errorMessage = error.localizedDescription
        }
    }

    func reloadDraft() async {
        guard let api = deps?.api() else { return }
        phase = .reloading
        do {
            let latest = try await api.artifactDraft(payload.draftID)
            payload = latest.confirmCardPayload
            if !latest.draft.allowAutoUpdateOptIn {
                autoUpdate = false
            }
            if !WebPublishing.Lifetime.presets.contains(selectedLifetime) {
                selectedLifetime = payload.normalizedLifetime
            }
            if latest.draft.status == .pending {
                phase = .pending
            } else if latest.draft.status == .declined {
                phase = .declined
            } else {
                phase = .settled(latest.draft.status)
            }
        } catch {
            phase = .pending
            errorMessage = error.localizedDescription
        }
    }

    @discardableResult
    func publish() async -> WebPublishing.Artifact? {
        guard phase == .pending, let api = deps?.api() else { return nil }
        phase = .publishing
        errorMessage = nil
        draftChangedNotice = false

        do {
            let artifact = try await api.publishArtifactDraft(
                id: payload.draftID,
                expectedRevision: payload.revision,
                contentSHA256: payload.contentSHA256,
                lifetime: selectedLifetime,
                autoUpdate: payload.allowAutoUpdateOptIn ? autoUpdate : false
            )
            phase = .published(artifact)
            return artifact
        } catch let apiError as APIError
            where apiError.webPublishingConflict == .draftChanged || apiError.webPublishingConflict == .revisionConflict {
            draftChangedNotice = true
            await reloadDraft()
            return nil
        } catch {
            phase = .pending
            errorMessage = error.localizedDescription
            return nil
        }
    }

    @discardableResult
    func decline() async -> Bool {
        guard phase == .pending, let api = deps?.api() else { return false }
        phase = .declining
        errorMessage = nil
        do {
            _ = try await api.declineArtifactDraft(id: payload.draftID, expectedRevision: payload.revision)
            phase = .declined
            return true
        } catch let apiError as APIError
            where apiError.webPublishingConflict == .draftChanged || apiError.webPublishingConflict == .revisionConflict {
            draftChangedNotice = true
            await reloadDraft()
            return false
        } catch {
            phase = .pending
            errorMessage = error.localizedDescription
            return false
        }
    }
}
