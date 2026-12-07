import Foundation
import PersonaWire
import TasksKernel

/// The assistant's switch for the Personal To-dos module and its restart (#24893): what the iPhone shows on Personal
/// To-dos' page while the module is not up, once To-dos has split. `GET` / `PUT /api/v1/assistant/modules` and
/// `POST /api/v1/managers/{id}/restart`, as the web's Labs page and its Personal To-dos page use them.
public actor PersonalTodosModuleSwitch {
    public nonisolated let manager: TaskManagerID
    private let transport: TaskTransport
    public static let moduleID = "personal-todos"

    public init(transport: TaskTransport, manager: TaskManagerID) {
        self.transport = transport
        self.manager = manager
    }

    /// Where the module stands on the assistant.
    public struct State: Decodable, Equatable, Sendable {
        public let enabled: [String]
        public let disabled: [String]
        public let loaded: [String]

        public init(enabled: [String] = [], disabled: [String] = [], loaded: [String] = []) {
            self.enabled = enabled
            self.disabled = disabled
            self.loaded = loaded
        }

        private enum CodingKeys: String, CodingKey { case enabled, disabled, loaded }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            enabled = try values.decodeIfPresent([String].self, forKey: .enabled) ?? []
            disabled = try values.decodeIfPresent([String].self, forKey: .disabled) ?? []
            loaded = try values.decodeIfPresent([String].self, forKey: .loaded) ?? []
        }

        /// The module runs on the assistant.
        public var isLoaded: Bool { loaded.contains(PersonalTodosModuleSwitch.moduleID) }

        /// The module is saved on: switched on, or running without a saved choice.
        public var isOn: Bool {
            let id = PersonalTodosModuleSwitch.moduleID
            if disabled.contains(id) { return false }
            return enabled.contains(id) || loaded.contains(id)
        }
    }

    public func state() async throws -> State {
        try await transport.request(["assistant", "modules"], manager: manager).decode(State.self)
    }

    /// Saves the module switched on; it runs after the assistant's next restart.
    public func turnOn() async throws -> State {
        let body = try JSONEncoder().encode(["module": Self.moduleID, "state": "enabled"])
        return try await transport.request(["assistant", "modules"], method: "PUT", manager: manager, body: body)
            .decode(State.self)
    }

    /// Asks the hub to restart the assistant; false when it answers that it will not.
    public func restart() async throws -> Bool {
        try await transport.request(["managers", manager.rawValue, "restart"], method: "POST").decode(RestartReply.self).ok
    }

    private struct RestartReply: Decodable {
        let ok: Bool
    }
}
