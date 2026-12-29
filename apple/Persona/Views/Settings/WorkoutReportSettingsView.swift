#if os(iOS)
import SwiftUI

struct WorkoutReportSettingsView: View {
    @Environment(AppModel.self) private var model
    private var reports: WorkoutReports { model.workoutReports }

    var body: some View {
        SettingsForm {
            HealthIntakeSyncSettings()
            HealthOfflineCacheSettings()
            MedicationSharingSettings()
            ModuleViews(place: .healthSettings)
            Section {
                SettingsSwitchRow(title: String(localized: "Automatic workout reports"),
                                  symbol: Theme.Icon.health, isOn: Binding(
                                    get: { reports.isEnabled(for: model) },
                                    set: { value in
                                        guard let scope = reports.verifiedScope(for: model) else { return }
                                        Task {
                                            guard scope == reports.verifiedScope(for: model) else { return }
                                            await reports.setEnabled(value, model: model)
                                        }
                                    }))
                .disabled(!reports.canToggle(for: model))
            } footer: {
                // Which mode this build is in (#2526): right after a workout with HealthKit background delivery, else on opening.
                if reports.immediate {
                    Text("Off by default. After you enable this, a workout of at least 10 minutes is reported right after it is saved to Health, even while Persona is closed: its measurements go to your hub to create a report. Older workouts are not imported. Reports already submitted may finish after you turn this off.")
                } else {
                    Text("Off by default. After you enable this, opening Persona checks for new workouts of at least 10 minutes and sends their measurements to your hub to create a report. Older workouts are not imported. Reports already submitted may finish after you turn this off.")
                }
            }
            Section {
                Text("Reports contain measurement cards, heart-rate and pace charts when data is available, a comparison with your recent workouts of the same kind, and a brief summary. Health read permissions are managed in iOS Settings; an empty result can also mean access was not granted.")
            }
            let rejectedReports = reports.rejectedReports(for: model)
            if !rejectedReports.isEmpty {
                Section {
                    Text(String(localized: "\(rejectedReports.count) workout reports couldn't be accepted by this hub and stay on this device."))
                        .foregroundStyle(Theme.caution)
                        .accessibilityIdentifier("workout-reports-rejected-count")
                } footer: {
                    Text("They won't be sent again automatically. Later workouts are still uploaded.")
                }
            }
            if let error = reports.error(for: model) {
                Section { Text(error).foregroundStyle(Theme.caution) }
            }
        }
        .themedPage()
        .detailTitle(String(localized: "Health"))
    }
}

/// Which of the medications kept in Health Persona may read (#70). They are shared one by one in a system list that needs the
/// app on screen, so a button opens it (a tool cannot). It follows the Apple Health switch, whose tools include
/// `phone_medications`; an iPad has neither the tool nor the button.
private struct MedicationSharingSettings: View {
    @Environment(AppModel.self) private var model
    @State private var choosing = false

    var body: some View {
        if MedicationAccess.isSupported, !model.isDemo, PhoneDataSource.health.isActive {
            Section {
                Button {
                    Task { await choose() }
                } label: {
                    SettingsRow(title: String(localized: "Choose Medications to Share"), symbol: Theme.Icon.medications, tint: Theme.accent)
                }
                .modifier(SettingsButtonLook())
                .disabled(choosing)
                .accessibilityIdentifier("settings.health.medications")
                .bareListRow()
            } footer: {
                Text("Read only. iOS lists the medications you keep in Health and you pick them one by one. Persona can then read those medications and the doses you log for them to answer you or handle things for you, such as sorting your Inbox. iOS shows the list only until you tap Allow or Don't Allow. To change it later, open iOS Settings › Privacy & Security › Health › Persona › Medications.")
            }
        }
    }

    /// The system's list of medications to share (`MedicationAccess.chooseShared`): closing it is no error. Once the user has
    /// answered it, iOS shows nothing, so the page says where to change it.
    private func choose() async {
        choosing = true
        defer { choosing = false }
        do {
            guard try await MedicationAccess.chooseShared() == .notShown else { return }
            model.toast = Toast(String(localized: "If you didn't see the list, follow the path under the button to change what you share."), duration: .seconds(6))
        } catch where MedicationAccess.wasCancelled(error) {
            return
        } catch {
            model.toast = Toast(String(localized: "Couldn't open the medication list in Health"), style: .error)
        }
    }
}
#endif
