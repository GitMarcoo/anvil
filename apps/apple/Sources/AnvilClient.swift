import Foundation

// The Anvil HTTP API, as the app uses it. Requests carry a personal access
// token (Settings → Your account → New access token in the dashboard), so
// they act as that user and only see their work.

struct AnvilUser: Decodable {
    let id: String
    let email: String
    let name: String
}

struct AnvilThread: Decodable, Identifiable, Hashable {
    let id: String
    let name: String
    let state: String?
    let agent: String?
}

/// Where a session is continued: for Claude Code, its Remote Control session in
/// the Claude app (url once Anvil found it, otherwise the app's session list).
struct AnvilAgentLink: Decodable {
    let agent: String
    let name: String?
    let url: String?
    let listUrl: String?

    var openURL: URL? { URL(string: url ?? listUrl ?? "") }
}

struct AnvilWorkspace: Decodable, Identifiable, Hashable {
    let id: String
    let status: String
    let mode: String
    let agent: String?
    let repo: String?
    let title: String?
    let isMain: Bool?
    let error: String?
    let sleepReason: String?
    let agentState: String?
    let createdAt: String?
    let lastActivityAt: String?
    let threads: [AnvilThread]?

    /// The four groups the dashboard sorts workspaces into.
    var state: WorkspaceState {
        switch status {
        case "failed", "stale": return .needsYou
        case "creating", "restoring": return .working
        case "running":
            if agentState == "working" || (threads ?? []).contains(where: { $0.state == "working" }) { return .working }
            return .active
        default: return .sleeping
        }
    }

    var repoName: String { Self.shortName(of: repo) }

    /// "app" for https://git.example.com/acme/app.git.
    static func shortName(of repo: String?) -> String {
        guard let repo, !repo.isEmpty else { return "" }
        let last = repo.split(whereSeparator: { $0 == "/" || $0 == ":" }).last.map(String.init) ?? repo
        return last.hasSuffix(".git") ? String(last.dropLast(4)) : last
    }

    var displayName: String {
        if let title, !title.isEmpty { return title }
        let name = repoName
        return name.isEmpty ? "Workspace \(id.prefix(6))" : (isMain == true ? "\(name) · Main" : name)
    }

    var canAddSession: Bool {
        ["running", "stopped", "stale"].contains(status) && (mode == "terminal" || mode == "opencode-web")
    }
}

enum WorkspaceState: String {
    case needsYou = "Needs you", working = "Working", active = "Active", sleeping = "Sleeping"
}

struct AnvilRepository: Decodable, Identifiable, Hashable {
    let fullName: String
    let cloneUrl: String
    let source: String?
    var id: String { cloneUrl }
}

struct AnvilConfig: Decodable {
    let defaultTemplate: String?
    let defaultWorkspaceRoot: String?
}

enum Agent: String, CaseIterable, Identifiable {
    case claude, codex, opencode, gemini
    var id: String { rawValue }
    var label: String {
        switch self {
        case .claude: return "Claude Code"
        case .codex: return "Codex"
        case .opencode: return "OpenCode"
        case .gemini: return "Gemini"
        }
    }
    /// Claude Code and Codex take the task as their first message.
    var takesTask: Bool { self == .claude || self == .codex }

    func template(config: AnvilConfig?) -> String {
        switch self {
        case .claude: return "docker/sandbox-templates:claude-code"
        case .codex: return "docker/sandbox-templates:codex"
        case .gemini: return "docker/sandbox-templates:gemini"
        case .opencode:
            if let configured = config?.defaultTemplate, !configured.isEmpty { return configured }
            return "docker/sandbox-templates:opencode"
        }
    }
}

struct AnvilError: LocalizedError {
    let message: String
    var errorDescription: String? { message }
}

struct AnvilClient {
    let server: URL
    let token: String

    private func request(_ path: String, method: String = "GET", body: [String: Any]? = nil) async throws -> Data {
        guard let url = URL(string: path, relativeTo: server) else { throw AnvilError(message: "Invalid address") }
        var request = URLRequest(url: url, timeoutInterval: 30)
        request.httpMethod = method
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if let body {
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = try JSONSerialization.data(withJSONObject: body)
        }
        let (data, response) = try await URLSession.shared.data(for: request)
        guard let http = response as? HTTPURLResponse else { throw AnvilError(message: "No response from Anvil") }
        guard (200..<300).contains(http.statusCode) else {
            if http.statusCode == 401 { throw AnvilError(message: "The access token was not accepted. Create a new one in Settings → Your account.") }
            let message = (try? JSONDecoder().decode([String: String].self, from: data))?["error"]
                ?? String(data: data, encoding: .utf8) ?? ""
            throw AnvilError(message: message.isEmpty ? "Anvil answered \(http.statusCode)" : message)
        }
        return data
    }

    private func get<T: Decodable>(_ path: String, as type: T.Type) async throws -> T {
        try JSONDecoder().decode(T.self, from: try await request(path))
    }

    func me() async throws -> AnvilUser { try await get("/me", as: AnvilUser.self) }

    func config() async throws -> AnvilConfig { try await get("/config", as: AnvilConfig.self) }

    func workspaces() async throws -> [AnvilWorkspace] {
        struct List: Decodable { let sessions: [AnvilWorkspace] }
        return try await get("/sessions", as: List.self).sessions.filter { $0.status != "deleted" }
    }

    func workspace(_ id: String) async throws -> AnvilWorkspace {
        try await get("/sessions/\(escape(id))", as: AnvilWorkspace.self)
    }

    func repositories() async throws -> [AnvilRepository] {
        struct List: Decodable { let repositories: [AnvilRepository] }
        return try await get("/repositories", as: List.self).repositories
    }

    /// Creates a terminal workspace whose agent starts as soon as the sandbox
    /// is ready, with the task as its first message.
    func createWorkspace(repo: String, agent: Agent, task: String, config: AnvilConfig?) async throws -> AnvilWorkspace {
        let body: [String: Any] = [
            "repo": repo, "mode": "terminal", "agent": agent.rawValue, "template": agent.template(config: config),
            "workspaceRoot": config?.defaultWorkspaceRoot ?? "", "keepWorkspace": true, "isMain": false,
            "autoStart": false, "startAgent": true, "instruction": task
        ]
        return try JSONDecoder().decode(AnvilWorkspace.self, from: try await request("/sessions", method: "POST", body: body))
    }

    /// Adds a session on its own branch to a running workspace and starts its agent.
    func addSession(to workspace: String, agent: Agent, task: String) async throws -> AnvilThread {
        var body: [String: Any] = ["agent": agent.rawValue, "instruction": task, "start": true]
        if task.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            let formatter = DateFormatter()
            formatter.dateFormat = "HHmmss"
            body["name"] = "session " + formatter.string(from: Date())
        }
        return try JSONDecoder().decode(AnvilThread.self, from: try await request("/sessions/\(escape(workspace))/threads", method: "POST", body: body))
    }

    func restart(_ workspace: String) async throws {
        _ = try await request("/sessions/\(escape(workspace))/restart", method: "POST")
    }

    /// Where the workspace's (or session's) agent is continued.
    func agentLink(workspace: String, thread: String? = nil) async throws -> AnvilAgentLink {
        let query = thread.map { "?thread=\(escape($0))" } ?? ""
        return try await get("/sessions/\(escape(workspace))/agent/link\(query)", as: AnvilAgentLink.self)
    }

    /// Signs the app's web view in to the dashboard: Anvil turns the access
    /// token into a dashboard sign-in cookie (POST /auth/app-session).
    func dashboardCookies() async throws -> [HTTPCookie] {
        guard let url = URL(string: "/auth/app-session", relativeTo: server) else { return [] }
        var request = URLRequest(url: url, timeoutInterval: 30)
        request.httpMethod = "POST"
        request.httpShouldHandleCookies = false
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        let (_, response) = try await URLSession.shared.data(for: request)
        guard let http = response as? HTTPURLResponse, (200..<300).contains(http.statusCode) else {
            throw AnvilError(message: "Could not sign in to the dashboard")
        }
        var fields: [String: String] = [:]
        for (key, value) in http.allHeaderFields {
            if let key = key as? String, let value = value as? String { fields[key] = value }
        }
        return HTTPCookie.cookies(withResponseHeaderFields: fields, for: url)
    }

    /// The dashboard page for a workspace, or for the Start screen.
    func dashboardURL(workspace: String? = nil, thread: String? = nil) -> URL {
        var components = URLComponents(url: server.appendingPathComponent("ui/"), resolvingAgainstBaseURL: false)!
        if let workspace {
            components.queryItems = [URLQueryItem(name: "session", value: workspace)] + (thread.map { [URLQueryItem(name: "thread", value: $0)] } ?? [])
        } else {
            components.queryItems = [URLQueryItem(name: "view", value: "home")]
        }
        return components.url ?? server
    }

    private func escape(_ value: String) -> String {
        value.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/"))) ?? value
    }
}
