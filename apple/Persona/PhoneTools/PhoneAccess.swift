import Contacts
import CoreLocation
import EventKit
import Foundation
import HealthKit
import os
import Photos
import UserNotifications

// MARK: - Contacts

enum ContactsAccess {
    static func status() -> PhoneAuthStatus {
        switch CNContactStore.authorizationStatus(for: .contacts) {
        case .authorized: .granted
        case .limited: .limited
        case .denied, .restricted: .denied
        case .notDetermined: .notDetermined
        @unknown default: .notDetermined
        }
    }

    static func request() async -> PhoneAuthStatus {
        let store = CNContactStore()
        do {
            _ = try await store.requestAccess(for: .contacts)
        } catch {
            // The prompt could not be shown; status() reports the real answer.
        }
        return status()
    }

    static func requireAccess() throws {
        switch status() {
        case .granted, .limited: return
        case .denied: throw ToolFailure(.denied, "通讯录 / Contacts") // i18n-ignore
        case .notDetermined:
            throw ToolFailure(.denied, "通讯录尚未授权 / Contacts access has not been requested yet") // i18n-ignore
        case .notNeeded: return
        case .unavailable:
            throw ToolFailure(.unavailable, "此设备不支持通讯录 / Contacts is not available on this device") // i18n-ignore
        }
    }
}

// MARK: - Calendar and reminders

enum CalendarAccess {
    static func status() -> PhoneAuthStatus {
        classify(EKEventStore.authorizationStatus(for: .event))
    }

    static func reminderStatus() -> PhoneAuthStatus {
        classify(EKEventStore.authorizationStatus(for: .reminder))
    }

    /// Both, asked off the main thread: each is a synchronous call to EventKit's daemon, and asking them as the app
    /// connected held the main thread 50–150 ms on a Mac (the first call opens the connection, #1337).
    static func statusesOffMain() async -> (events: PhoneAuthStatus, reminders: PhoneAuthStatus) {
        let (events, reminders) = await Task.detached {
            (EKEventStore.authorizationStatus(for: .event), EKEventStore.authorizationStatus(for: .reminder))
        }.value
        return (classify(events), classify(reminders))
    }

    static func requestEvents() async -> PhoneAuthStatus {
        let store = EKEventStore()
        do {
            _ = try await store.requestFullAccessToEvents()
        } catch {}
        return status()
    }

    static func requestReminders() async -> PhoneAuthStatus {
        let store = EKEventStore()
        do {
            _ = try await store.requestFullAccessToReminders()
        } catch {}
        return reminderStatus()
    }

    static func requireEvents() throws {
        switch status() {
        case .granted, .limited: return
        case .denied: throw ToolFailure(.denied, "日历 / Calendar") // i18n-ignore
        case .notDetermined: throw ToolFailure(.denied, "日历尚未授权 / Calendar access has not been requested yet") // i18n-ignore
        case .notNeeded: return
        case .unavailable: throw ToolFailure(.unavailable, "此设备不支持日历 / Calendar is not available on this device") // i18n-ignore
        }
    }

    static func requireReminders() throws {
        switch reminderStatus() {
        case .granted, .limited: return
        case .denied: throw ToolFailure(.denied, "提醒事项 / Reminders") // i18n-ignore
        case .notDetermined: throw ToolFailure(.denied, "提醒事项尚未授权 / Reminders access has not been requested yet") // i18n-ignore
        case .notNeeded: return
        case .unavailable: throw ToolFailure(.unavailable, "此设备不支持提醒事项 / Reminders is not available on this device") // i18n-ignore
        }
    }

    private static func classify(_ status: EKAuthorizationStatus) -> PhoneAuthStatus {
        switch status {
        case .fullAccess: .granted
        case .writeOnly: .limited
        case .denied, .restricted: .denied
        case .notDetermined: .notDetermined
        @unknown default: .notDetermined
        }
    }
}

// MARK: - Location

enum LocationAccess {
    static func status() -> PhoneAuthStatus {
        switch CLLocationManager().authorizationStatus {
        case .authorizedWhenInUse, .authorizedAlways: .granted
        case .denied, .restricted: .denied
        case .notDetermined: .notDetermined
        @unknown default: .notDetermined
        }
    }

    /// While Using or Always (`status` calls both granted): whether a read can work while Persona isn't open (#13200).
    static func level() -> LocationLevel {
        LocationLevel(CLLocationManager().authorizationStatus)
    }

    /// Shows the system prompt and waits for the user's answer (or for an
    /// existing answer to be reported).
    static func request() async -> PhoneAuthStatus {
        if status() != .notDetermined { return status() }
        let waiter = LocationAuthorizationWaiter()
        await waiter.wait()
        return status()
    }
}

/// Bridges `CLLocationManagerDelegate.locationManagerDidChangeAuthorization`
/// to async/await. CoreLocation creates its manager on the main thread, so the
/// waiter has to stay there too.
final class LocationAuthorizationWaiter: NSObject, CLLocationManagerDelegate {
    private let manager = CLLocationManager()
    private var resume: (() -> Void)?

    func wait() async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            resume = { continuation.resume() }
            manager.delegate = self
            if manager.authorizationStatus == .notDetermined {
                manager.requestWhenInUseAuthorization()
            } else {
                finish()
            }
        }
    }

    func locationManagerDidChangeAuthorization(_ manager: CLLocationManager) {
        guard manager.authorizationStatus != .notDetermined else { return }
        finish()
    }

    private func finish() {
        let pending = resume
        resume = nil
        pending?()
    }
}

// MARK: - Health

/// HealthKit deliberately never tells an app whether *read* access was granted,
/// so the best we can do is remember that the user was asked. A denied read
/// permission shows up later as empty results, not as an error.
enum HealthAccess {
    nonisolated private static let askedKey = PrefKey.phoneAuthHealthAsked.name
    private static var store: HKHealthStore { HealthStoreShared.shared }
    private static let recoveryLock = OSAllocatedUnfairLock(initialState: false)
    private static var recoveryTask: Task<Void, Never>?

    /// Synchronous cached check: reads only the local UserDefaults flag so `@MainActor` callers (app launch,
    /// `PhoneToolRegistry`, Settings) never block on a synchronous `HKHealthStore.authorizationStatus(for:)` XPC
    /// if `healthd` stalls (notably on iOS 27.2 Simulator). When the flag is absent, recovery runs once off the main
    /// actor via `startLostFlagRecoveryIfNeeded()`.
    static func cachedStatus() -> PhoneAuthStatus {
        guard healthDataAvailable() else { return .unavailable }
        if UserDefaults.standard.pref(.phoneAuthHealthAsked) { return .granted }
        startLostFlagRecoveryIfNeeded()
        return .notDetermined
    }

    /// Test hook replacing `HKHealthStore.isHealthDataAvailable()`. Nil reads HealthKit directly.
    nonisolated(unsafe) static var isHealthDataAvailable: (@Sendable () -> Bool)? = nil

    /// Test hook replacing the off-main-actor HealthKit write-status check used by `recoverLostFlag()`.
    /// When nil, `recoverLostFlag()` queries `HKHealthStore.authorizationStatus(for:)` on a utility queue.
    nonisolated(unsafe) static var askedByHealthKit: (@Sendable () -> Bool)? = nil

    private static func healthDataAvailable() -> Bool {
        isHealthDataAvailable?() ?? HKHealthStore.isHealthDataAvailable()
    }

    /// Kicks off one background check per process to restore `askedKey` if a reinstall/restore cleared UserDefaults
    /// while HealthKit still remembers Persona's write authorization prompts.
    static func startLostFlagRecoveryIfNeeded() {
        guard healthDataAvailable(),
              !UserDefaults.standard.pref(.phoneAuthHealthAsked)
        else { return }
        let shouldStart = recoveryLock.withLock { started in
            if started { return false }
            started = true
            return true
        }
        guard shouldStart else { return }
        recoveryTask = Task {
            defer { recoveryTask = nil }
            guard await recoverLostFlag() else { return }
            NotificationCenter.default.post(name: .phoneAccessAnswered, object: nil)
            #if os(iOS)
            HealthSummaryObserver.shared.sync()
            #endif
            _ = await HealthTool.refreshSnapshot(allowPrompt: false)
        }
    }

    /// Runs the HealthKit write-status check off `@MainActor` via GCD (`DispatchQueue.global(qos: .utility)`) so
    /// even a permanently stalled `healthd` XPC cannot pin the main thread or Swift Concurrency's worker pool.
    @discardableResult
    static func recoverLostFlag() async -> Bool {
        guard healthDataAvailable(),
              !UserDefaults.standard.pref(.phoneAuthHealthAsked)
        else { return false }
        let probe = askedByHealthKit
        let writeTypes = HealthTool.writeTypes
        let asked = await withCheckedContinuation { (continuation: CheckedContinuation<Bool, Never>) in
            DispatchQueue.global(qos: .utility).async {
                if let probe {
                    continuation.resume(returning: probe())
                } else {
                    let healthStore = HealthStoreShared.shared
                    continuation.resume(
                        returning: writeTypes.contains { healthStore.authorizationStatus(for: $0) != .notDetermined }
                    )
                }
            }
        }
        guard !Task.isCancelled, asked else { return false }
        UserDefaults.standard.setPref(true, for: .phoneAuthHealthAsked)
        return true
    }

    /// Clears the in-process recovery latch for unit tests (`HealthAccessTests`).
    static func resetRecoveryForTesting() {
        recoveryTask?.cancel()
        recoveryTask = nil
        recoveryLock.withLock { $0 = false }
    }

    static func request() async -> PhoneAuthStatus {
        guard healthDataAvailable() else { return .unavailable }
        let read = HealthTool.readTypes
        do {
            // The AI write tool only: intake sync requests its own two write types when explicitly enabled.
            _ = try await store.requestAuthorization(toShare: HealthTool.writeTypes, read: read)
            UserDefaults.standard.setPref(true, for: .phoneAuthHealthAsked)
            recoveryTask?.cancel()
            recoveryTask = nil
            #if os(iOS)
            HealthSummaryObserver.shared.sync()
            #endif
        } catch {
            // Leave the flag alone so the settings screen can offer to try again.
        }
        return cachedStatus()
    }

    /// The relay may only attempt reads after the existing Health source switch and system permission request.
    /// HealthKit does not expose per-type read grants, so `.granted` means "allowed to attempt", not proof for every type.
    /// This deliberately does not start the old write-authorization recovery flow or any HealthKit query.
    nonisolated static func relayPermission() -> HealthBridgePermission {
        guard PhoneDataSource.health.isEnabled else { return .denied }
        let available = isHealthDataAvailable?() ?? HKHealthStore.isHealthDataAvailable()
        guard available else { return .unavailable }
        return UserDefaults.standard.pref(.phoneAuthHealthAsked) ? .granted : .unknown
    }

    static func requireAccess() throws {
        guard healthDataAvailable() else {
            throw ToolFailure(.unavailable, "此设备不支持健康数据 / Health data is not available on this device") // i18n-ignore
        }
        guard cachedStatus() != .notDetermined else {
            throw ToolFailure(.denied, "健康数据尚未授权 / Health access has not been requested yet") // i18n-ignore
        }
    }
}

// MARK: - Photos

enum PhotosAccess {
    static func status() -> PhoneAuthStatus {
        switch PHPhotoLibrary.authorizationStatus(for: .readWrite) {
        case .authorized: .granted
        case .limited: .limited
        case .denied, .restricted: .denied
        case .notDetermined: .notDetermined
        @unknown default: .notDetermined
        }
    }

    static func request() async -> PhoneAuthStatus {
        _ = await PHPhotoLibrary.requestAuthorization(for: .readWrite)
        return status()
    }

    static func requireAccess() throws {
        switch status() {
        case .granted, .limited: return
        case .denied: throw ToolFailure(.denied, "照片 / Photos") // i18n-ignore
        case .notDetermined: throw ToolFailure(.denied, "照片尚未授权 / Photos access has not been requested yet") // i18n-ignore
        case .notNeeded: return
        case .unavailable: throw ToolFailure(.unavailable, "此设备不支持照片 / Photos is not available on this device") // i18n-ignore
        }
    }
}

// MARK: - Notifications

enum NotificationsAccess {
    /// Last known answer, refreshed at launch, after prompting and when the app
    /// comes back to the foreground. Notifications are also useful while the
    /// answer is "not determined": the first post asks for permission.
    static private(set) var cached: PhoneAuthStatus = .notDetermined

    static func cachedStatus() -> PhoneAuthStatus { cached }

    static func refresh() async {
        let settings = await UNUserNotificationCenter.current().notificationSettings()
        switch settings.authorizationStatus {
        case .authorized, .provisional, .ephemeral: cached = .granted
        case .denied: cached = .denied
        case .notDetermined: cached = .notDetermined
        @unknown default: cached = .notDetermined
        }
    }

    static func request() async -> PhoneAuthStatus {
        _ = try? await UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound, .badge])
        await refresh()
        return cached
    }
}
