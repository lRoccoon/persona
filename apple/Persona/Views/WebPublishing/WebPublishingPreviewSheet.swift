import SwiftUI
import WebKit

/// Target for opening a validated publishing-origin preview (`/p/<token>/`) or live page (`/s/<token>/`).
struct WebPublishingPreviewTarget: Identifiable, Equatable {
    let id = UUID()
    let title: String
    let url: URL
    let isLivePage: Bool
}

/// Isolated in-app web preview strictly scoped to the Hub's configured publishing origin.
/// Uses an ephemeral `.nonPersistent()` WKWebView data store and blocks cross-origin main-frame navigation
/// so untrusted page content never shares cookies/storage with Persona or navigates back to the App origin.
struct WebPublishingPreviewSheet: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(\.openURL) private var openURL
    let target: WebPublishingPreviewTarget
    @State private var reloadToken = 0
    @State private var isLoading = true
    @State private var loadError: String?

    private var originHost: String {
        target.url.host(percentEncoded: false) ?? target.url.absoluteString
    }

    var body: some View {
        NavigationStack {
            VStack(spacing: Theme.Space.flush) {
                isolatedBanner
                Divider()
                ZStack {
                    IsolatedPublishingWebView(
                        url: target.url,
                        reloadToken: reloadToken,
                        isLoading: $isLoading,
                        loadError: $loadError
                    )
                    if isLoading {
                        ProgressView()
                            .frame(maxWidth: .infinity, maxHeight: .infinity)
                            .background(Theme.pageBackground.opacity(0.6))
                    } else if let loadError {
                        EmptyStateView(
                            symbol: Theme.Icon.error,
                            title: String(localized: "Couldn't Load Preview [Web Publishing]"),
                            message: loadError,
                            action: (String(localized: "Try Again [Web Publishing]"), { reloadToken += 1 })
                        )
                        .padding(Theme.Space.l)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .background(Theme.pageBackground)
                    }
                }
            }
            .background(Theme.pageBackground)
            .navigationTitle(target.title.isEmpty ? String(localized: "Untitled Page [Web Publishing]") : target.title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(id: "web-publishing-preview-close") { dismiss() }
                ToolbarItemGroup(placement: .topBarTrailing) {
                    Button {
                        Haptics.tap()
                        reloadToken += 1
                    } label: {
                        ThemedIcon(Theme.Icon.reload)
                    }
                    .accessibilityLabel(String(localized: "Refresh [Web Publishing]"))
                    .accessibilityIdentifier("web-publishing-preview-reload")

                    if target.isLivePage {
                        ShareLink(item: target.url) {
                            ThemedIcon(Theme.Icon.share)
                        }
                        .accessibilityLabel(String(localized: "Share Link [Web Publishing]"))
                    }

                    Button {
                        Haptics.tap()
                        openURL(target.url)
                    } label: {
                        ThemedIcon(Theme.Icon.safari)
                    }
                    .accessibilityLabel(String(localized: "Open in Browser [Web Publishing]"))
                    .accessibilityIdentifier("web-publishing-preview-external")
                }
            }
        }
        .accessibilityIdentifier("web-publishing-preview-sheet")
    }

    private var isolatedBanner: some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(Theme.Icon.protection)
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
            Text(target.isLivePage
                 ? String(localized: "Published on \(originHost) [Web Publishing]")
                 : String(localized: "Isolated preview on \(originHost) [Web Publishing]"))
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
                .lineLimit(1)
            Spacer(minLength: Theme.Space.xs)
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.s)
        .background(Theme.Fill.well)
    }
}

/// Pure navigation policy helper so main-frame origin isolation is directly unit-testable without WebKit.
nonisolated enum PublishingWebNavigationGuard {
    /// Allows initial and same-origin navigations on the validated publishing origin only.
    static func allowsMainFrameNavigation(to candidate: URL?, allowedOriginOf initialURL: URL) -> Bool {
        guard let candidate,
              let scheme = candidate.scheme?.lowercased(), scheme == "https" || scheme == "http",
              let initialScheme = initialURL.scheme?.lowercased(), scheme == initialScheme,
              let host = candidate.host(percentEncoded: true)?.lowercased(),
              let initialHost = initialURL.host(percentEncoded: true)?.lowercased(),
              host == initialHost
        else { return false }

        let candidatePort = candidate.port ?? (scheme == "https" ? 443 : 80)
        let initialPort = initialURL.port ?? (initialScheme == "https" ? 443 : 80)
        return candidatePort == initialPort
    }
}

private struct IsolatedPublishingWebView: UIViewRepresentable {
    let url: URL
    let reloadToken: Int
    @Binding var isLoading: Bool
    @Binding var loadError: String?

    func makeCoordinator() -> Coordinator {
        Coordinator(initialURL: url, isLoading: $isLoading, loadError: $loadError)
    }

    func makeUIView(context: Context) -> WKWebView {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        config.allowsInlineMediaPlayback = true
        let webView = WKWebView(frame: .zero, configuration: config)
        webView.navigationDelegate = context.coordinator
        webView.allowsBackForwardNavigationGestures = false
        context.coordinator.lastReloadToken = reloadToken
        context.coordinator.lastURL = url
        var request = URLRequest(url: url)
        request.cachePolicy = .reloadIgnoringLocalCacheData
        webView.load(request)
        return webView
    }

    func updateUIView(_ webView: WKWebView, context: Context) {
        if context.coordinator.lastURL != url || context.coordinator.lastReloadToken != reloadToken {
            context.coordinator.initialURL = url
            context.coordinator.lastURL = url
            context.coordinator.lastReloadToken = reloadToken
            var request = URLRequest(url: url)
            request.cachePolicy = .reloadIgnoringLocalCacheData
            webView.load(request)
        }
    }

    final class Coordinator: NSObject, WKNavigationDelegate {
        var initialURL: URL
        var lastURL: URL?
        var lastReloadToken = 0
        @Binding var isLoading: Bool
        @Binding var loadError: String?

        init(initialURL: URL, isLoading: Binding<Bool>, loadError: Binding<String?>) {
            self.initialURL = initialURL
            self._isLoading = isLoading
            self._loadError = loadError
        }

        func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction) async -> WKNavigationActionPolicy {
            if navigationAction.targetFrame?.isMainFrame != false {
                let allowed = PublishingWebNavigationGuard.allowsMainFrameNavigation(
                    to: navigationAction.request.url,
                    allowedOriginOf: initialURL
                )
                return allowed ? .allow : .cancel
            }
            return .allow
        }

        func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) {
            isLoading = true
            loadError = nil
        }

        func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
            isLoading = false
        }

        func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
            if (error as NSError).code == NSURLErrorCancelled { return }
            isLoading = false
            loadError = error.localizedDescription
        }

        func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
            if (error as NSError).code == NSURLErrorCancelled { return }
            isLoading = false
            loadError = error.localizedDescription
        }
    }
}
