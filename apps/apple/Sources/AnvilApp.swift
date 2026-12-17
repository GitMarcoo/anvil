import SwiftUI

@main
struct AnvilApp: App {
    @State private var model = AppModel()

    var body: some Scene {
        WindowGroup {
            RootView()
                .environment(model)
                .preferredColorScheme(.dark)
                .tint(.anvilAccent)
        }
        #if os(macOS)
        .defaultSize(width: 1100, height: 760)
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("New Session") { model.tab = .start; model.focusTask += 1 }
                    .keyboardShortcut("n")
            }
        }
        #endif
    }
}

extension Color {
    static let anvilAccent = Color(red: 0.95, green: 0.60, blue: 0.29)
    static let anvilBackground = Color(red: 0.063, green: 0.067, blue: 0.075)
    static let anvilPanel = Color(red: 0.094, green: 0.098, blue: 0.106)
}

enum AppTab: Hashable { case start, workspaces, dashboard, account }

@MainActor
struct RootView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        @Bindable var model = model
        Group {
            if model.signedIn {
                TabView(selection: $model.tab) {
                    NavigationStack { StartView() }
                        .tabItem { Label("Start", systemImage: "arrow.up.circle") }
                        .tag(AppTab.start)
                    NavigationStack { WorkspacesView() }
                        .tabItem { Label("Workspaces", systemImage: "terminal") }
                        .tag(AppTab.workspaces)
                    DashboardView()
                        .tabItem { Label("Dashboard", systemImage: "rectangle.on.rectangle") }
                        .tag(AppTab.dashboard)
                    NavigationStack { AccountView() }
                        .tabItem { Label("Account", systemImage: "person.crop.circle") }
                        .tag(AppTab.account)
                }
            } else if model.restoring {
                ProgressView("Connecting to Anvil…")
            } else {
                SignInView()
            }
        }
        .task { await model.restore() }
    }
}

@MainActor
struct SignInView: View {
    @Environment(AppModel.self) private var model
    @State private var address = UserDefaults.standard.string(forKey: "server") ?? ""
    @State private var token = ""
    @State private var busy = false
    @State private var error: String?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                Image(systemName: "hammer.fill")
                    .font(.system(size: 34))
                    .foregroundStyle(Color.anvilAccent)
                Text("Connect to Anvil").font(.largeTitle.bold())
                Text("Use your Anvil server's address and a personal access token. Create the token in the Anvil dashboard under Settings → Your account → New access token.")
                    .foregroundStyle(.secondary)
                VStack(alignment: .leading, spacing: 6) {
                    Text("Anvil address").font(.subheadline.weight(.semibold))
                    TextField("https://anvil.example.com", text: $address)
                        .textFieldStyle(.roundedBorder)
                        .autocorrectionDisabled()
                        #if os(iOS)
                        .textInputAutocapitalization(.never)
                        .keyboardType(.URL)
                        #endif
                }
                VStack(alignment: .leading, spacing: 6) {
                    Text("Access token").font(.subheadline.weight(.semibold))
                    SecureField("anv_…", text: $token)
                        .textFieldStyle(.roundedBorder)
                }
                if let error { Text(error).foregroundStyle(.red).font(.callout) }
                Button {
                    Task {
                        busy = true
                        defer { busy = false }
                        do { try await model.signIn(address: address, token: token) } catch { self.error = error.localizedDescription }
                    }
                } label: {
                    Text(busy ? "Connecting…" : "Connect").frame(maxWidth: .infinity).padding(.vertical, 6)
                }
                .buttonStyle(.borderedProminent)
                .disabled(busy || address.isEmpty || token.isEmpty)
            }
            .padding(24)
            .frame(maxWidth: 520)
            .frame(maxWidth: .infinity)
        }
        .background(Color.anvilBackground)
    }
}

@MainActor
struct AccountView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Form {
            if let user = model.user {
                Section("Signed in") {
                    LabeledContent("Name", value: user.name)
                    LabeledContent("Email", value: user.email)
                    if let server = model.server { LabeledContent("Server", value: server.host ?? server.absoluteString) }
                }
            }
            Section {
                Button("Disconnect", role: .destructive) { model.signOut() }
            } footer: {
                Text("Removes the access token from this device. Revoke it in the dashboard under Settings → Your account.")
            }
        }
        .navigationTitle("Account")
    }
}
