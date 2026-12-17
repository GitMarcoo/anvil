import Foundation
import Observation

/// A session the user just started from the Start screen, followed until its
/// agent is running.
struct Launch: Identifiable, Equatable {
    enum Phase: Equatable { case waking, starting, failed(String) }
    let id = UUID()
    let workspaceID: String
    var threadID: String?
    var label: String
    let agent: Agent
    var phase: Phase
}

struct DashboardTarget: Equatable {
    let workspace: String
    let thread: String?
}

@MainActor
@Observable
final class AppModel {
    var server: URL?
    var user: AnvilUser?
    var workspaces: [AnvilWorkspace] = []
    var repositories: [AnvilRepository] = []
    var config: AnvilConfig?
    var launches: [Launch] = []
    var loaded = false
    var lastError: String?
    /// A workspace (and session) to show in the Dashboard tab.
    var openTarget: DashboardTarget?
    var tab: AppTab = .start
    /// Bumped to put the cursor in the Start screen's task field (⌘N on a Mac).
    var focusTask = 0
    /// True while the saved sign-in is being checked at launch.
    var restoring = false

    private var token: String?
    private var pollTask: Task<Void, Never>?

    var client: AnvilClient? {
        guard let server, let token else { return nil }
        return AnvilClient(server: server, token: token)
    }

    var signedIn: Bool { client != nil && user != nil }

    init() {
        if let saved = UserDefaults.standard.string(forKey: "server"), let url = URL(string: saved) {
            server = url
        }
        token = Keychain.read()
        restoring = server != nil && token != nil
    }

    /// Checks a server address and access token, and keeps them when they work.
    func signIn(address: String, token newToken: String) async throws {
        var text = address.trimmingCharacters(in: .whitespacesAndNewlines)
        if !text.contains("://") { text = "https://" + text }
        while text.hasSuffix("/") { text.removeLast() }
        guard let url = URL(string: text + "/"), url.host != nil else { throw AnvilError(message: "Enter Anvil's address, such as https://anvil.example.com") }
        let candidate = AnvilClient(server: url, token: newToken.trimmingCharacters(in: .whitespacesAndNewlines))
        let me = try await candidate.me()
        server = url
        token = candidate.token
        user = me
        UserDefaults.standard.set(url.absoluteString, forKey: "server")
        Keychain.save(candidate.token)
        startPolling()
    }

    func signOut() {
        pollTask?.cancel()
        Keychain.delete()
        token = nil
        user = nil
        workspaces = []
        repositories = []
        launches = []
        loaded = false
    }

    /// Restores the saved sign-in at launch.
    func restore() async {
        defer { restoring = false }
        guard let client, user == nil else { return }
        do {
            user = try await client.me()
            startPolling()
        } catch {
            lastError = error.localizedDescription
        }
    }

    func startPolling() {
        pollTask?.cancel()
        pollTask = Task { [weak self] in
            await self?.loadStatic()
            while !Task.isCancelled {
                await self?.refresh()
                try? await Task.sleep(for: .seconds(4))
            }
        }
    }

    func loadStatic() async {
        guard let client else { return }
        config = try? await client.config()
        if let repos = try? await client.repositories() { repositories = repos }
    }

    func refresh() async {
        guard let client else { return }
        do {
            workspaces = try await client.workspaces()
            loaded = true
            lastError = nil
        } catch {
            lastError = error.localizedDescription
        }
    }

    /// Starts a new workspace on repo, or a new session in an existing
    /// workspace (waking it first), with agent and task.
    func start(repo: String?, workspace: AnvilWorkspace?, agent: Agent, task: String) async throws {
        guard let client else { return }
        let instruction = agent.takesTask ? task.trimmingCharacters(in: .whitespacesAndNewlines) : ""
        if let repo {
            let created = try await client.createWorkspace(repo: repo, agent: agent, task: instruction, config: config)
            launches.insert(Launch(workspaceID: created.id, label: AnvilWorkspace.shortName(of: repo), agent: agent, phase: .starting), at: 0)
        } else if let workspace {
            var launch = Launch(workspaceID: workspace.id, label: workspace.displayName, agent: agent, phase: workspace.status == "running" ? .starting : .waking)
            launches.insert(launch, at: 0)
            do {
                if workspace.status != "running" {
                    try await client.restart(workspace.id)
                    try await waitUntilRunning(workspace.id, client: client)
                }
                let thread = try await client.addSession(to: workspace.id, agent: agent, task: instruction)
                launch.threadID = thread.id
                launch.label = "\(thread.name) · \(workspace.displayName)"
                launch.phase = .starting
            } catch {
                launch.phase = .failed(error.localizedDescription)
                replace(launch)
                throw error
            }
            replace(launch)
        }
        launches = Array(launches.prefix(4))
        await refresh()
    }

    private func replace(_ launch: Launch) {
        if let index = launches.firstIndex(where: { $0.id == launch.id }) { launches[index] = launch }
    }

    private func waitUntilRunning(_ id: String, client: AnvilClient) async throws {
        for _ in 0..<90 {
            let workspace = try await client.workspace(id)
            if workspace.status == "running" { return }
            if workspace.status == "failed" || workspace.status == "stale" {
                throw AnvilError(message: workspace.error ?? "The workspace could not start")
            }
            try await Task.sleep(for: .seconds(2))
        }
        throw AnvilError(message: "The workspace took too long to start")
    }

    /// What a launch card says, from the latest workspace list.
    func status(of launch: Launch) -> (text: String, tone: Tone) {
        switch launch.phase {
        case .failed(let message): return (message, .bad)
        case .waking: return ("Waking the workspace…", .busy)
        case .starting: break
        }
        guard let workspace = workspaces.first(where: { $0.id == launch.workspaceID }),
              workspace.status != "creating", workspace.status != "restoring" else {
            return ("Creating the sandbox…", .busy)
        }
        if workspace.status == "failed" || workspace.status == "stale" {
            return (workspace.error ?? "The sandbox could not start", .bad)
        }
        let state = launch.threadID.flatMap { id in workspace.threads?.first(where: { $0.id == id })?.state } ?? workspace.agentState
        switch state {
        case "working": return ("Agent is working", .good)
        case "idle": return ("Agent is ready", .good)
        default: return ("Starting the agent…", .busy)
        }
    }

    enum Tone { case busy, good, bad }

    /// The agent of a workspace, or of one of its sessions (Claude Code unless
    /// the session or workspace says otherwise, as on the server).
    func agent(of workspace: AnvilWorkspace, thread: AnvilThread?) -> String {
        if let thread { return thread.agent ?? workspace.agent ?? Agent.claude.rawValue }
        return workspace.agent ?? ""
    }

    /// The Claude app link for a Claude Code workspace or session, or nil when
    /// it is shown in the dashboard instead (Codex pairs from there).
    func appURL(workspace: String, thread: String?, agent: String) async -> URL? {
        guard agent == Agent.claude.rawValue, let client else { return nil }
        if let link = try? await client.agentLink(workspace: workspace, thread: thread), let url = link.openURL {
            return url
        }
        return URL(string: "https://claude.ai/code")
    }

    /// Opens a workspace or session: Claude Code in the Claude app, everything
    /// else in the Dashboard tab.
    func open(workspace: String, thread: String?, agent: String, openURL: (URL) -> Void) async {
        if let url = await appURL(workspace: workspace, thread: thread, agent: agent) {
            openURL(url)
        } else {
            showInDashboard(workspace: workspace, thread: thread)
        }
    }

    func showInDashboard(workspace: String, thread: String?) {
        openTarget = DashboardTarget(workspace: workspace, thread: thread)
        tab = .dashboard
    }
}
