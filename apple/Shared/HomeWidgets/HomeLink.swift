import Foundation

/// The Attention widget's one-tap destinations. The existing Persona and Inbox paths also work without compose.
nonisolated enum HomeQuickAction: Equatable, Sendable {
    case message(conversationID: String?)
    case newConversation
    case inbox

    var url: URL {
        switch self {
        case .message(let id):
            var link = URLComponents(string: "persona://open/persona?compose=1")!
            if let id, !id.isEmpty { link.queryItems?.append(URLQueryItem(name: "conversation", value: id)) }
            return link.url!
        case .newConversation:
            return URL(string: "persona://open/persona/new?compose=1")!
        case .inbox:
            return HomeLink.widget("inbox")
        }
    }

    init?(url: URL) {
        if url == Self.inbox.url {
            self = .inbox
            return
        }
        guard let link = URLComponents(url: url, resolvingAgainstBaseURL: false),
              link.scheme == "persona", link.host == "open", link.port == nil,
              link.user == nil, link.password == nil,
              link.queryItems?.first(where: { $0.name == "compose" })?.value == "1" else { return nil }
        switch link.percentEncodedPath {
        case "/persona":
            let id = link.queryItems?.first(where: { $0.name == "conversation" })?.value
            self = .message(conversationID: id == "" ? nil : id)
        case "/persona/new":
            self = .newConversation
        default:
            return nil
        }
    }
}

nonisolated enum HomeLink {
    static func widget(_ kind: String) -> URL { URL(string: "persona://widget/\(kind)")! }

    static func session(_ row: HomeSnapshot.AgentRow) -> URL? {
        let parts = row.id.split(separator: "/", maxSplits: 1, omittingEmptySubsequences: false)
        guard parts.count == 2, !parts[0].isEmpty, !parts[1].isEmpty else { return nil }
        var link = URLComponents(string: "persona://open")!
        link.queryItems = [URLQueryItem(name: "machine", value: String(parts[0])), URLQueryItem(name: "session", value: String(parts[1]))]
        return link.url
    }

    static func inboxItem(_ id: String) -> URL { item(id, under: "inbox") }
    static func todo(_ id: String) -> URL { item(id, under: "todos") }

    /// The same Calendar hand-off as the app's phone calendar event detail.
    static func calendar(at start: Double) -> URL {
        URL(string: "calshow:\(Date(timeIntervalSince1970: start).timeIntervalSinceReferenceDate)")!
    }

    private static func item(_ id: String, under path: String) -> URL {
        var allowed = CharacterSet.urlPathAllowed
        allowed.remove(charactersIn: "/")
        let segment = id.addingPercentEncoding(withAllowedCharacters: allowed) ?? ""
        return URL(string: "persona://open/\(path)/\(segment)")!
    }
}
