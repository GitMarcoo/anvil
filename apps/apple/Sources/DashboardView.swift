import SwiftUI
import WebKit
#if os(iOS)
import UIKit
#endif

// The full Anvil dashboard (terminals, preview, review) in a web view. The
// app's access token is turned into a dashboard sign-in once per launch, so
// there is no second sign-in.
@MainActor
struct DashboardView: View {
    @Environment(AppModel.self) private var model
    @State private var ready = false

    var body: some View {
        Group {
            if let client = model.client, ready {
                WebView(url: client.dashboardURL(workspace: model.openTarget?.workspace, thread: model.openTarget?.thread))
                    .ignoresSafeArea(.container, edges: .bottom)
            } else {
                ProgressView("Opening the dashboard…")
            }
        }
        .background(Color.anvilBackground)
        .task { await signInWebView() }
    }

    private func signInWebView() async {
        guard !ready, let client = model.client else { return }
        do {
            let cookies = try await client.dashboardCookies()
            let store = WKWebsiteDataStore.default().httpCookieStore
            for cookie in cookies { await store.setCookie(cookie) }
            ready = true
        } catch {
            // Older Anvil servers have no /auth/app-session: the dashboard
            // then shows its own sign-in.
            ready = true
        }
    }
}

#if os(iOS)
typealias PlatformViewRepresentable = UIViewRepresentable
#else
typealias PlatformViewRepresentable = NSViewRepresentable
#endif

@MainActor
struct WebView: PlatformViewRepresentable {
    let url: URL

    final class Coordinator {
        var loaded: URL?
    }

    func makeCoordinator() -> Coordinator { Coordinator() }

    #if os(iOS)
    func makeUIView(context: Context) -> WKWebView { makeWebView() }
    func updateUIView(_ view: WKWebView, context: Context) { load(view, context.coordinator) }
    #else
    func makeNSView(context: Context) -> WKWebView { makeWebView() }
    func updateNSView(_ view: WKWebView, context: Context) { load(view, context.coordinator) }
    #endif

    private func makeWebView() -> WKWebView {
        let configuration = WKWebViewConfiguration()
        configuration.websiteDataStore = .default()
        let view = WKWebView(frame: .zero, configuration: configuration)
        view.allowsBackForwardNavigationGestures = true
        #if os(iOS)
        view.isOpaque = false
        view.backgroundColor = UIColor(red: 0.063, green: 0.067, blue: 0.075, alpha: 1)
        #endif
        return view
    }

    private func load(_ view: WKWebView, _ coordinator: Coordinator) {
        guard coordinator.loaded != url else { return }
        coordinator.loaded = url
        view.load(URLRequest(url: url))
    }
}
