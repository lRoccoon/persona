import Foundation
import Observation
import PersonaWire

/// Settings › Notifications › Extension alerts (#13402, design sections 9 and 14): one owner-wide mute switch per
/// alert category an enabled extension declares with `contributes.notification_categories[]`. The list is
/// `GET /api/v1/extensions/-/notification-categories` (the generated `ExtensionAlertCategories`); the mute is the
/// same contribution PUT the extension page's Provides list uses
/// (`APIClient.setExtensionContribution(..., point: "notification_categories", ...)`), stored on the hub and enforced
/// for every device. The section is shown only when the hub announces `extension_notify_categories` and the list is
/// non-empty; the model never derives switch state, titles or status words.
@MainActor @Observable final class ExtensionAlertsModel {
    struct Deps {
        var api: () -> APIClient?
        var features: () -> Set<String>
        /// The Persona app always uses the paired owner credential. The categories route is scope `-`: an extension
        /// token (held only by extension programs) gets 403, so the rows stay disabled without full credentials.
        var fullCredentials: () -> Bool

        static var live: Deps {
            .init(api: { AppModel.shared.api },
                  features: { AppModel.shared.hubFeatures },
                  fullCredentials: { true })
        }
    }

    /// The hub hello/health feature that announces category enforcement and the kept list route
    /// (`server/internal/proto/features_extension_notify_categories.go`).
    static let feature = "extension_notify_categories"
    /// The manifest contribution point whose items are alert categories.
    static let point = "notification_categories"

    private(set) var categories: [ExtensionAlertCategory] = []
    private(set) var loading = false
    /// Categories whose PUT is in flight, keyed `extension/id`; their rows disable while the write runs.
    private(set) var changing: Set<String> = []
    /// The footer message: a failed toggle's reason; nil shows the section's explanatory footer.
    private(set) var error: String?

    @ObservationIgnored private let deps: Deps

    init(deps: Deps = .live) {
        self.deps = deps
    }

    /// The hub announces category enforcement; without it the section never appears and nothing is fetched.
    var featureAvailable: Bool { deps.features().contains(Self.feature) }

    /// The section has rows to draw; an empty list (or a read that failed) hides it.
    var showsSection: Bool { !categories.isEmpty }

    /// The category's current switch state from the last server answer, with the optimistic edit applied.
    func isOn(_ category: ExtensionAlertCategory) -> Bool {
        categories.first { Self.same($0, category) }?.enabled ?? category.enabled
    }

    func isChanging(_ category: ExtensionAlertCategory) -> Bool {
        changing.contains(Self.key(category))
    }

    /// A row's switch is usable when the category allows disabling and this client has full owner credentials; the
    /// per-row in-flight guard also disables it while its own PUT runs.
    func canToggle(_ category: ExtensionAlertCategory) -> Bool {
        category.canDisable && deps.fullCredentials() && !isChanging(category)
    }

    /// The row's secondary line. The extension's display name (server-localized in the request language) is always
    /// present; when the switch is dimmed for a stable, plain-language reason the localized reason is appended after
    /// a middle dot, matching the web (#23142) and Android (#23289) rows. A read-only extension's category
    /// (`can_disable=false`, configured in the assistant's configuration file rather than managed through the API)
    /// directs the owner there; a row whose own PUT is in flight carries the shared Saving word.
    func rowDetail(_ category: ExtensionAlertCategory) -> String {
        let name = category.extensionName
        if !category.canDisable {
            return "\(name) · \(String(localized: "Set in this assistant's configuration file; change it there"))"
        }
        if isChanging(category) {
            return "\(name) · \(String(localized: "Saving…"))"
        }
        return name
    }

    /// Loads the categories once per page appearance. Fetches only behind the feature gate; a 404 or any read failure
    /// leaves the list empty so the section hides rather than showing an error row (the gate means a current hub).
    func load() async {
        guard featureAvailable else {
            categories = []
            return
        }
        guard let api = deps.api() else { return }
        loading = true
        defer { loading = false }
        do {
            let answer = try await api.extensionAlertCategories()
            categories = answer?.categories ?? []
            error = nil
        } catch {
            if !error.isCancellation {
                self.error = error.shown ?? error.localizedDescription
            }
        }
    }

    /// Flips one category at once. The PUT is the existing contribution switch, so the mute is owner-wide, audited
    /// and reaches the extension as `initialize.active`; the returned detail is ignored because the row keeps its
    /// optimistic value and reverts with a message if the hub refuses.
    func set(_ category: ExtensionAlertCategory, on: Bool) async {
        guard featureAvailable, category.canDisable, deps.fullCredentials(),
              !changing.contains(Self.key(category)),
              let api = deps.api() else { return }
        guard let index = categories.firstIndex(where: { Self.same($0, category) }) else { return }
        let before = categories[index].enabled
        categories[index].enabled = on
        error = nil
        let key = Self.key(category)
        changing.insert(key)
        defer { changing.remove(key) }
        do {
            _ = try await api.setExtensionContribution(category.extension.rawValue,
                                                       point: Self.point,
                                                       id: category.id.rawValue,
                                                       enabled: on)
        } catch {
            if let rollback = categories.firstIndex(where: { Self.same($0, category) }) {
                categories[rollback].enabled = before
            }
            self.error = String(localized: "Couldn't change this alert: \(error.shown ?? error.localizedDescription)")
        }
    }

    private static func same(_ lhs: ExtensionAlertCategory, _ rhs: ExtensionAlertCategory) -> Bool {
        lhs.extension == rhs.extension && lhs.id == rhs.id
    }

    private static func key(_ category: ExtensionAlertCategory) -> String {
        category.rowKey
    }
}

extension ExtensionAlertCategory {
    /// Stable row identity: the declaring extension id plus the category id (the model's in-flight key). The wire
    /// struct's synthesized `Hashable` also includes `enabled`, which the optimistic toggle and the failure rollback
    /// mutate; keying `ForEach` on the whole value with `id: \.self` would remove and re-insert the row on every
    /// toggle, losing the Toggle's own animation and VoiceOver focus (docs/apple/performance.md P6).
    var rowKey: String {
        // `extension` is a reserved keyword and the wire property is declared with backticks; escape it here so it
        // is a valid bare expression inside the interpolation (a `category.extension` member access needs no escape).
        "\(`extension`.rawValue)/\(id.rawValue)"
    }
}
