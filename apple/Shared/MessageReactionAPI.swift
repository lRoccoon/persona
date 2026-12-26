#if os(iOS)
import Foundation
import PersonaWire

extension ServerConfig {
    /// Socket pin rotation changes the transport, without changing the authenticated account.
    nonisolated var reactionAuthority: ServerConfig { ServerConfig(url: url, token: token, access: access) }
}

extension APIClient {
    func pinReactionAuthority() -> APIClient {
        guard let wait = requestRoute else { return self }
        let authority = config.reactionAuthority
        var client = self
        client.requestRoute = {
            guard let route = try await wait(), route.reactionAuthority == authority else { throw CancellationError() }
            return route
        }
        return client
    }

    func messageReactions(_ path: String, cursor: String?) async throws -> MessageReactions.Page {
        try await getDecodedOffMain(path, query: cursor.map { ["cursor": $0] } ?? [:], as: MessageReactions.Page.self)
    }

    func updateMessageReaction(_ path: String, change: MessageReactions.Change, remove: Bool) async throws -> MessageReactions.Receipt {
        let data = try await request(remove ? "DELETE" : "PUT", path, body: change)
        return try JSON.decoder.decode(MessageReactions.Receipt.self, from: data)
    }
}
#endif
