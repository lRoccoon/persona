import Foundation

/// The web parity table (apple/Mac/parity.json): every route of the web client (web/src/lib/router.ts), every web
/// module (web/src/modules) and every Mac-only feature, with how the Mac app covers it. scripts/test/test_mac_web_parity.py
/// fails when the web gains a route, module or client feature this file does not list, so following the web is a
/// checklist, not a search.
public struct ParityTable: Codable, Equatable, Sendable {
    public enum Status: String, Codable, Sendable {
        /// Drawn by a Loom screen on the Mac.
        case native
        /// The everyday part is native; the rest opens the hub's web page.
        case hybrid
        /// Opens the hub's web page at the same route.
        case web
        /// Not offered on the Mac, with a reason.
        case none
    }

    public struct Entry: Codable, Equatable, Sendable {
        public var status: Status
        public var screen: String?
        public var note: String?
    }

    public var routes: [String: Entry]
    public var modules: [String: Entry]
    public var mac: [String: Entry]
    public var clientFeaturesDeferred: [String]

    enum CodingKeys: String, CodingKey {
        case routes, modules, mac
        case clientFeaturesDeferred = "client_features_deferred"
    }

    public nonisolated static func load(_ url: URL) async throws -> ParityTable {
        try JSONDecoder().decode(ParityTable.self, from: Data(contentsOf: url))
    }

    /// The screen that draws a route, nil when the route opens the web page.
    public func screen(for route: String) -> String? {
        guard let entry = routes[route], entry.status == .native || entry.status == .hybrid else { return nil }
        return entry.screen
    }
}
