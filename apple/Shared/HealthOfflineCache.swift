import Foundation
import PersonaWire

/// Wire types for the Manager Health module's transient 48-hour offline daily health summary cache.
nonisolated enum HealthOfflineCache {
    static let settingsPath = "/api/v1/assistant/health/offline-cache/settings"
    static let summaryPath = "/api/v1/assistant/health/offline-cache/summary"
    static let cachePath = "/api/v1/assistant/health/offline-cache"

    nonisolated struct DeviceMeta: Codable, Sendable, Equatable, Identifiable {
        var credentialID: String
        var deviceName: String
        var asOf: String
        var expiresAt: String
        var metricsCount: Int
        var payloadBytes: Int

        var id: String { credentialID }

        private nonisolated enum CodingKeys: String, CodingKey {
            case credentialID = "credential_id"
            case deviceName = "device_name"
            case asOf = "as_of"
            case expiresAt = "expires_at"
            case metricsCount = "metrics_count"
            case payloadBytes = "payload_bytes"
        }
    }

    nonisolated struct SettingsResponse: Codable, Sendable, Equatable {
        var enabled: Bool
        var revision: Int64
        var ttlHours: Int
        var devices: [DeviceMeta]

        private nonisolated enum CodingKeys: String, CodingKey {
            case enabled, revision, devices
            case ttlHours = "ttl_hours"
        }
    }

    nonisolated struct SettingsUpdateRequest: Encodable, Sendable, Equatable {
        var enabled: Bool
        var revision: Int64
    }

    nonisolated struct SettingsUpdateResponse: Codable, Sendable, Equatable {
        var enabled: Bool
        var revision: Int64
        var ttlHours: Int
        var purged: Int64

        private nonisolated enum CodingKeys: String, CodingKey {
            case enabled, revision, purged
            case ttlHours = "ttl_hours"
        }
    }

    nonisolated struct SummaryUploadRequest: Encodable, Sendable, Equatable {
        var asOf: String
        var timeZone: String
        var windowDays: Int
        var metrics: [String]
        var rows: [String: [String: JSONValue]]

        private nonisolated enum CodingKeys: String, CodingKey {
            case metrics, rows
            case asOf = "as_of"
            case timeZone = "time_zone"
            case windowDays = "window_days"
        }
    }

    nonisolated struct SummaryUploadResponse: Codable, Sendable, Equatable {
        var unchanged: Bool
        var asOf: String
        var expiresAt: String
        var metricsCount: Int
        var payloadBytes: Int

        private nonisolated enum CodingKeys: String, CodingKey {
            case unchanged
            case asOf = "as_of"
            case expiresAt = "expires_at"
            case metricsCount = "metrics_count"
            case payloadBytes = "payload_bytes"
        }
    }

    nonisolated struct DeleteResponse: Codable, Sendable, Equatable {
        var deleted: Int64
    }
}

extension APIClient {
    func healthOfflineCacheSettings() async throws -> HealthOfflineCache.SettingsResponse {
        try await manager(nil).get(HealthOfflineCache.settingsPath)
    }

    func setHealthOfflineCacheSettings(enabled: Bool, revision: Int64) async throws -> HealthOfflineCache.SettingsUpdateResponse {
        let data = try await manager(nil).request(
            "PUT",
            HealthOfflineCache.settingsPath,
            body: HealthOfflineCache.SettingsUpdateRequest(enabled: enabled, revision: revision)
        )
        return try JSON.decoder.decode(HealthOfflineCache.SettingsUpdateResponse.self, from: data)
    }

    func uploadHealthOfflineCacheSummary(_ payload: HealthOfflineCache.SummaryUploadRequest) async throws -> HealthOfflineCache.SummaryUploadResponse {
        let data = try await manager(nil).request(
            "PUT",
            HealthOfflineCache.summaryPath,
            body: payload
        )
        return try JSON.decoder.decode(HealthOfflineCache.SummaryUploadResponse.self, from: data)
    }

    func deleteHealthOfflineCache(credentialID: String? = nil) async throws -> HealthOfflineCache.DeleteResponse {
        var query: [String: String] = [:]
        if let credentialID, !credentialID.isEmpty {
            query["credential_id"] = credentialID
        }
        let data = try await manager(nil).request("DELETE", HealthOfflineCache.cachePath, query: query)
        return try JSON.decoder.decode(HealthOfflineCache.DeleteResponse.self, from: data)
    }
}
