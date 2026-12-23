#if os(iOS) && canImport(PersonaIntegrations)
import Foundation
import Observation
import os
import PersonaIntegrations
import PersonaWire

/// Snapshot of the active hub's request route, credentials and extension route capability.
/// A change to any field rebuilds `IntegrationsClient` and `IntegrationsStore`; switching assistants on the
/// same hub keeps the same scope and reuses the existing Store (`docs/apple/integrations.md`).
nonisolated struct IntegrationsHubScope: Equatable, Sendable {
    var group: String
    var config: ServerConfig
    var routedBaseURL: URL
    var usesExtensionRoutes: Bool
    var isDemo: Bool

    /// Canonical hub base for building Integration API requests.
    static func normalizedBaseURL(from url: URL) -> URL {
        guard var components = URLComponents(url: url, resolvingAgainstBaseURL: false) else { return url }
        let scheme = components.scheme?.lowercased()
        components.scheme = scheme
        components.host = components.host?.lowercased()
        if (scheme == "https" && components.port == 443) || (scheme == "http" && components.port == 80) {
            components.port = nil
        }
        components.query = nil
        components.fragment = nil
        var path = components.percentEncodedPath
        while path.hasSuffix("/") { path.removeLast() }
        if path.hasSuffix("/api/v1") {
            path.removeLast("/api/v1".count)
            while path.hasSuffix("/") { path.removeLast() }
        }
        components.percentEncodedPath = path
        return components.url ?? url
    }

    @MainActor static func current(from model: AppModel) -> IntegrationsHubScope? {
        guard let hub = model.hub else { return nil }
        // The resolved address and tunnel map are not observable. Recheck when the socket changes state.
        _ = hub.live.state
        return snapshot(of: hub.api)
    }

    static func snapshot(of api: APIClient) -> IntegrationsHubScope {
        return IntegrationsHubScope(
            group: api.group,
            config: api.config,
            routedBaseURL: routedBaseURL(for: api.config),
            usesExtensionRoutes: api.extensionsAPI,
            isDemo: api.config.isDemo
        )
    }

    static func routedBaseURL(for config: ServerConfig) -> URL {
        // HubTransport looks up routes by the original configured address.
        normalizedBaseURL(from: HubTransport.resolve(config.url, hub: config.url))
    }
}

/// Keeps redirects disabled so device credentials and manager headers are never forwarded to another host,
/// and the response always comes from the requested route (`docs/apple/integrations.md`).
nonisolated final class IntegrationsNoRedirectDelegate: NSObject, URLSessionTaskDelegate, @unchecked Sendable {
    static let shared = IntegrationsNoRedirectDelegate()

    static let session: URLSession = {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.urlCache = nil
        configuration.requestCachePolicy = .reloadIgnoringLocalCacheData
        configuration.timeoutIntervalForRequest = 30
        configuration.timeoutIntervalForResource = 60
        return URLSession(configuration: configuration)
    }()

    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest,
        completionHandler: @escaping @Sendable (URLRequest?) -> Void
    ) {
        completionHandler(nil)
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didFinishCollecting metrics: URLSessionTaskMetrics) {
        HubRedirects.finished?(task, metrics)
    }
}

/// Builds the authenticated, no-redirect transport handed to `IntegrationsClient`.
nonisolated enum IntegrationsTransport {
    typealias ActiveConfig = @Sendable () async throws -> ServerConfig
    typealias RawSessionSend = @Sendable (URLRequest, URLSession) async throws -> (Data, URLResponse)

    static func prepare(
        _ request: URLRequest,
        config: ServerConfig,
        locale: String,
        clientMetadata: RequestClientMetadata = .current
    ) -> URLRequest {
        var prepared = request
        // Preserve X-Persona-Manager and other headers supplied by PersonaIntegrations.
        let managerHeader = prepared.value(forHTTPHeaderField: APIClient.managerHeader)
        config.authorize(&prepared)
        prepared.setValue(locale, forHTTPHeaderField: "Accept-Language")
        clientMetadata.apply(to: &prepared)
        if prepared.value(forHTTPHeaderField: "X-Client-Request-Id") == nil {
            prepared.setValue(String(UUID().uuidString.prefix(8)).lowercased(), forHTTPHeaderField: "X-Client-Request-Id")
        }
        if let managerHeader {
            prepared.setValue(managerHeader, forHTTPHeaderField: APIClient.managerHeader)
        }
        return prepared
    }

    /// Constructs a `PersonaIntegrations` transport using the app's hub credentials, locale, tunnel routing
    /// and no-redirect session, or delegates to an in-process `APIClient.Transport` for tests and demo mode.
    static func make(
        scope: IntegrationsHubScope,
        activeConfig: ActiveConfig? = nil,
        locale: @escaping @Sendable () -> String = { LanguageStore.shared.launched },
        localTransport: APIClient.Transport? = nil,
        clientMetadata: RequestClientMetadata = .current,
        send: @escaping RawSessionSend = { request, session in
            try await session.data(for: request, delegate: IntegrationsNoRedirectDelegate.shared)
        }
    ) -> IntegrationsClient.Transport {
        { request in
            // A Store stays bound to its hub and route. Its replacement builds requests for the new endpoint.
            if let activeConfig, try await activeConfig() != scope.config { throw CancellationError() }
            try Task.checkCancellation()
            guard IntegrationsHubScope.routedBaseURL(for: scope.config) == scope.routedBaseURL else {
                throw CancellationError()
            }
            let prepared = prepare(request, config: scope.config, locale: locale(), clientMetadata: clientMetadata)
            if let local = localTransport ?? (scope.isDemo ? APIClient.local : nil) {
                return try await adaptLocal(prepared, transport: local)
            }
            let session = scope.config.session(for: prepared, otherwise: IntegrationsNoRedirectDelegate.session)
            let (data, response) = try await send(prepared, session)
            guard let http = response as? HTTPURLResponse else {
                throw URLError(.badServerResponse)
            }
            return (data, http)
        }
    }

    private static func adaptLocal(
        _ request: URLRequest,
        transport: APIClient.Transport
    ) async throws -> (Data, HTTPURLResponse) {
        guard let url = request.url,
              let components = URLComponents(url: url, resolvingAgainstBaseURL: false) else {
            throw URLError(.badURL)
        }
        let path = components.percentEncodedPath
        var query: [String: String] = [:]
        var repeated: [URLQueryItem] = []
        for item in components.queryItems ?? [] {
            if query[item.name] == nil {
                query[item.name] = item.value ?? ""
            } else {
                repeated.append(item)
            }
        }
        let headers = request.allHTTPHeaderFields ?? [:]
        let localRequest = LocalRequest(
            method: request.httpMethod ?? "GET",
            path: path,
            query: query,
            repeated: repeated,
            body: request.httpBody,
            headers: headers,
            timeout: request.timeoutInterval
        )
        var responseHeaders: [String: String] = ["Content-Type": "application/json"]
        if let manager = request.value(forHTTPHeaderField: APIClient.managerHeader) {
            responseHeaders[APIClient.managerHeader] = manager
        }
        do {
            let data = try await transport(localRequest)
            guard let response = HTTPURLResponse(
                url: url,
                statusCode: 200,
                httpVersion: "HTTP/1.1",
                headerFields: responseHeaders
            ) else {
                throw URLError(.badServerResponse)
            }
            return (data, response)
        } catch let error as APIError {
            var payload: [String: JSONValue] = [:]
            for (key, value) in error.fields {
                payload[key] = .string(value)
            }
            if payload["error"] == nil, !error.message.isEmpty {
                payload["error"] = .string(error.message)
            }
            if let details = error.details {
                payload["details"] = details
            }
            let data = (try? JSON.encoder.encode(JSONValue.object(payload))) ?? Data()
            guard let response = HTTPURLResponse(
                url: url,
                statusCode: error.status,
                httpVersion: "HTTP/1.1",
                headerFields: responseHeaders
            ) else {
                throw URLError(.badServerResponse)
            }
            return (data, response)
        }
    }
}

/// Settings-owned lifecycle host for `IntegrationsStore`.
///
/// Kept with a trivial zero-argument initializer so views can hold it in `@State` without violating P3
/// (`docs/apple/performance.md`). Rebuilds the client and Store only when the hub, credentials or route
/// change; switching assistants on the same hub reuses the Store and dispatches `.selectManager`.
@MainActor @Observable
final class IntegrationsHost {
    typealias StoreFactory = (IntegrationsHubScope) -> IntegrationsStore

    private final class InFlightCatalogSync: Sendable {
        let manager: IntegrationManagerID
        private let cancelled = OSAllocatedUnfairLock(initialState: false)

        nonisolated init(manager: IntegrationManagerID) {
            self.manager = manager
        }

        nonisolated var isCancelled: Bool {
            cancelled.withLock { $0 }
        }

        nonisolated func markCancelled() {
            cancelled.withLock { $0 = true }
        }
    }

    private(set) var store: IntegrationsStore?
    private(set) var scope: IntegrationsHubScope?
    @ObservationIgnored private var factory: StoreFactory?
    @ObservationIgnored private var inFlightCatalogSync: InFlightCatalogSync?

    init() {}

    /// Test hook: inject a custom Store factory without altering the trivial `init()`.
    func configureFactory(_ customFactory: @escaping StoreFactory) {
        factory = customFactory
    }

    /// Resolves the actual selected manager ID from the hub's roster, falling back to the built-in assistant.
    static func selectedManagerID(in model: AppModel) -> IntegrationManagerID {
        let resolved: String
        if let roster = model.managerRoster {
            resolved = roster.owner(model.assistantManagerID)
        } else if let picked = model.assistantManagerID?.trimmingCharacters(in: .whitespacesAndNewlines), !picked.isEmpty {
            resolved = picked
        } else {
            resolved = "assistant"
        }
        return IntegrationManagerID(resolved)
    }

    /// Synchronizes the host with the active hub scope and selected assistant.
    /// Returns the active Store, creating a new one only when `newScope` differs from `scope`.
    @discardableResult
    func sync(
        scope newScope: IntegrationsHubScope?,
        manager: IntegrationManagerID,
        localTransport: APIClient.Transport? = nil,
        activeConfig: IntegrationsTransport.ActiveConfig? = nil
    ) async -> IntegrationsStore? {
        guard let newScope else {
            scope = nil
            store = nil
            inFlightCatalogSync = nil
            return nil
        }
        let activeStore: IntegrationsStore
        if scope == newScope, let existing = store {
            activeStore = existing
        } else {
            let built: IntegrationsStore
            if let factory {
                built = factory(newScope)
            } else {
                let transport = IntegrationsTransport.make(scope: newScope, activeConfig: activeConfig, localTransport: localTransport)
                let client = IntegrationsClient(
                    baseURL: newScope.routedBaseURL,
                    usesExtensionRoutes: newScope.usesExtensionRoutes,
                    language: { LanguageStore.shared.launched },
                    transport: transport
                )
                built = IntegrationsStore(client: client)
            }
            scope = newScope
            store = built
            inFlightCatalogSync = nil
            activeStore = built
        }
        let needsSelect = activeStore.viewState.manager != manager
        let needsRecoverIdle: Bool
        if case .idle = activeStore.viewState.catalog {
            needsRecoverIdle = true
        } else {
            needsRecoverIdle = false
        }
        let needsTakeoverCancelled: Bool
        if case .loading = activeStore.viewState.catalog,
           let current = inFlightCatalogSync,
           current.manager == manager,
           current.isCancelled {
            needsTakeoverCancelled = true
        } else {
            needsTakeoverCancelled = false
        }
        guard needsSelect || needsRecoverIdle || needsTakeoverCancelled else {
            return activeStore
        }
        let token = InFlightCatalogSync(manager: manager)
        inFlightCatalogSync = token
        await withTaskCancellationHandler {
            defer {
                if inFlightCatalogSync === token {
                    inFlightCatalogSync = nil
                }
            }
            if needsSelect {
                await activeStore.send(.selectManager(manager))
            } else {
                await activeStore.send(.refreshCatalog(manager))
            }
        } onCancel: {
            token.markCancelled()
        }
        return activeStore
    }

    /// Convenience entrypoint for SwiftUI `.task(id:)` using the live `AppModel`.
    func sync(model: AppModel) async {
        guard let hub = model.hub else {
            await sync(scope: nil, manager: Self.selectedManagerID(in: model))
            return
        }
        let activeConfig: IntegrationsTransport.ActiveConfig = { @MainActor [weak model, group = hub.group] in
            guard let model, let hub = model.hub, hub.group == group else { throw CancellationError() }
            // Wait for the same address selection used by APIClient, without waiting for the socket hello.
            _ = try await hub.live.waitForRoute()
            try Task.checkCancellation()
            guard model.hub === hub else { throw CancellationError() }
            return hub.config
        }
        // If the attempt was superseded, the transport waits for its replacement before sending.
        _ = try? await activeConfig()
        guard !Task.isCancelled, model.hub === hub else { return }
        let api = hub.api
        let newScope = IntegrationsHubScope.snapshot(of: api)
        let manager = Self.selectedManagerID(in: model)
        await sync(scope: newScope, manager: manager, localTransport: api.transport, activeConfig: activeConfig)
    }
}
#endif
