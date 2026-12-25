#if os(iOS)
import SwiftUI

struct HealthOfflineCacheSettings: View {
    @Environment(AppModel.self) private var model
    @State private var sync = HealthOfflineCacheSync.shared

    var body: some View {
        if sync.visible(model: model) {
            let devices = sync.devices(model: model)
            Section {
                SettingsSwitchRow(
                    title: String(localized: "Offline health summary cache"),
                    symbol: Theme.Icon.health,
                    accessibilityID: "health-offline-cache-toggle",
                    isOn: Binding(
                        get: { sync.isEnabled(model: model) },
                        set: { value in Task { await sync.setEnabled(value, model: model) } }
                    )
                )
                .disabled(sync.changing || sync.clearing || sync.scope(for: model) == nil)

                if sync.isEnabled(model: model) || !devices.isEmpty || sync.error(model: model) != nil {
                    statusRow(devices: devices)
                        .font(Theme.Font.secondary)
                        .accessibilityIdentifier("health-offline-cache-status")
                }

                if sync.isEnabled(model: model) || !devices.isEmpty {
                    Button(role: .destructive) {
                        Task { await sync.clearCache(model: model) }
                    } label: {
                        HStack {
                            Text(sync.clearing
                                 ? String(localized: "Clearing cached summaries…")
                                 : String(localized: "Clear cached summaries"))
                            if sync.clearing {
                                Spacer()
                                ProgressView()
                            }
                        }
                    }
                    .disabled(sync.changing || sync.clearing || sync.scope(for: model) == nil)
                    .accessibilityIdentifier("health-offline-cache-clear")
                }
            } footer: {
                Text("Off by default. When enabled on this iPhone, Persona caches up to 90 days of daily health summary metrics on your hub for 48 hours so your Health space can answer while your iPhone is unreachable. Turning this off clears all cached summaries immediately. Turning off Apple Health on this iPhone clears this device's cache.")
            }
            .task(id: sync.scope(for: model)) {
                await sync.load()
                await sync.refreshSettings(model: model)
            }
        }
    }

    @ViewBuilder
    private func statusRow(devices: [HealthOfflineCache.DeviceMeta]) -> some View {
        if let error = sync.error(model: model) {
            Text(error).foregroundStyle(Theme.caution)
        } else if let date = sync.lastUploadedAt(model: model) {
            (Text("Last cached") + Text(" · ") + Text(date, format: .relative(presentation: .named)))
                .foregroundStyle(.secondary)
        } else if devices.count == 1 {
            Text("Cached on hub (1 device)")
                .foregroundStyle(.secondary)
        } else if devices.count > 1 {
            Text("Cached on hub (\(devices.count) devices)")
                .foregroundStyle(.secondary)
        } else if sync.isEnabled(model: model) {
            Text("Waiting for next health summary refresh")
                .foregroundStyle(.secondary)
        }
    }
}
#endif
