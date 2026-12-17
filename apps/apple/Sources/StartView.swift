import SwiftUI

// The Start screen: describe the task, pick where and which agent, press Start.
// Anvil starts the sandbox and the agent on the server, so Claude Code
// sessions show up in the Claude app without opening the dashboard.
@MainActor
struct StartView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openURL) private var openURL
    @AppStorage("start.target") private var target = "new"
    @AppStorage("start.repo") private var repo = ""
    @AppStorage("start.workspace") private var workspaceID = ""
    @AppStorage("start.agent") private var agentRaw = Agent.claude.rawValue
    @State private var task = ""
    @State private var busy = false
    @State private var error: String?
    @FocusState private var taskFocused: Bool

    private var agent: Agent { Agent(rawValue: agentRaw) ?? .claude }
    private var candidates: [AnvilWorkspace] {
        model.workspaces.filter(\.canAddSession).sorted {
            ($0.status == "running" ? 0 : 1, $0.isMain == true ? 0 : 1) < ($1.status == "running" ? 0 : 1, $1.isMain == true ? 0 : 1)
        }
    }
    private var canStart: Bool {
        !busy && (target == "new" ? !repo.trimmingCharacters(in: .whitespaces).isEmpty : candidates.contains { $0.id == workspaceID })
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                Text("What should Anvil work on?")
                    .font(.title2.bold())
                composer
                if !model.launches.isEmpty { launches }
            }
            .padding()
            .frame(maxWidth: 640)
            .frame(maxWidth: .infinity)
        }
        .background(Color.anvilBackground)
        .navigationTitle("Start")
        .onAppear(perform: pickDefaults)
        .onChange(of: model.repositories) { pickDefaults() }
        .onChange(of: model.workspaces) { pickDefaults() }
        .onChange(of: model.focusTask) { taskFocused = true }
    }

    private var composer: some View {
        VStack(alignment: .leading, spacing: 14) {
            ZStack(alignment: .topLeading) {
                TextEditor(text: $task)
                    .focused($taskFocused)
                    .scrollContentBackground(.hidden)
                    .frame(minHeight: 110)
                    .disabled(!agent.takesTask)
                if task.isEmpty {
                    Text(agent.takesTask ? "Describe the task, or leave empty to start a blank session" : "\(agent.label) starts without a task; type it in the session")
                        .foregroundStyle(.tertiary)
                        .padding(.top, 8)
                        .padding(.leading, 5)
                        .allowsHitTesting(false)
                }
            }
            .padding(8)
            .background(Color.black.opacity(0.25), in: RoundedRectangle(cornerRadius: 12))

            Picker("Where", selection: $target) {
                Text("New workspace").tag("new")
                Text("Existing workspace").tag("existing")
            }
            .pickerStyle(.segmented)
            .labelsHidden()

            if target == "new" {
                if model.repositories.isEmpty {
                    TextField("Repository URL", text: $repo)
                        .textFieldStyle(.roundedBorder)
                        .autocorrectionDisabled()
                        #if os(iOS)
                        .textInputAutocapitalization(.never)
                        #endif
                } else {
                    Picker("Repository", selection: $repo) {
                        ForEach(model.repositories) { repository in
                            Text(repository.fullName).tag(repository.cloneUrl)
                        }
                    }
                }
            } else {
                Picker("Workspace", selection: $workspaceID) {
                    ForEach(candidates) { workspace in
                        Text(workspace.displayName + (workspace.status == "running" ? "" : " (wakes it)")).tag(workspace.id)
                    }
                }
                Text("Adds a session on its own branch to this workspace. No new sandbox needed.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: 8) {
                    ForEach(Agent.allCases) { option in
                        Button { agentRaw = option.rawValue } label: {
                            Text(option.label)
                                .font(.subheadline.weight(.semibold))
                                .padding(.horizontal, 13)
                                .padding(.vertical, 7)
                                .foregroundStyle(option == agent ? Color.anvilAccent : Color.secondary)
                                .background(option == agent ? Color.anvilAccent.opacity(0.14) : .clear, in: Capsule())
                                .overlay(Capsule().strokeBorder(option == agent ? Color.anvilAccent.opacity(0.7) : Color.secondary.opacity(0.3)))
                        }
                        .buttonStyle(.plain)
                        .accessibilityAddTraits(option == agent ? .isSelected : [])
                    }
                }
            }

            if agent == .claude {
                Text("The session appears in the Claude app under Code once the agent is ready.")
                    .font(.caption).foregroundStyle(.secondary)
            } else if agent == .codex {
                Text("To continue in the ChatGPT app, open the session in the Dashboard tab and press Pair phone.")
                    .font(.caption).foregroundStyle(.secondary)
            }
            if let error { Text(error).font(.callout).foregroundStyle(.red) }

            Button(action: start) {
                Label(busy ? "Starting…" : "Start", systemImage: "arrow.up")
                    .font(.headline)
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, 6)
            }
            .buttonStyle(.borderedProminent)
            .keyboardShortcut(.return, modifiers: .command)
            .disabled(!canStart)
        }
        .padding(14)
        .background(Color.anvilPanel, in: RoundedRectangle(cornerRadius: 18))
        .overlay(RoundedRectangle(cornerRadius: 18).strokeBorder(Color.white.opacity(0.1)))
    }

    private var launches: some View {
        VStack(spacing: 8) {
            ForEach(model.launches) { launch in
                let status = model.status(of: launch)
                HStack(spacing: 12) {
                    Circle()
                        .fill(status.tone == .good ? Color.green : status.tone == .bad ? Color.red : Color.anvilAccent)
                        .frame(width: 9, height: 9)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(launch.label).font(.subheadline.weight(.semibold)).lineLimit(1)
                        Text(status.text).font(.caption).foregroundStyle(status.tone == .bad ? Color.red : Color.secondary).lineLimit(2)
                    }
                    Spacer()
                    if status.tone != .bad {
                        Button(launch.agent == .claude ? "Open in Claude" : "Open") {
                            Task { await model.open(workspace: launch.workspaceID, thread: launch.threadID, agent: launch.agent.rawValue) { openURL($0) } }
                        }
                        .buttonStyle(.bordered)
                    }
                }
                .padding(12)
                .background(Color.anvilPanel, in: RoundedRectangle(cornerRadius: 14))
            }
        }
    }

    private func pickDefaults() {
        if repo.isEmpty || (!model.repositories.isEmpty && !model.repositories.contains { $0.cloneUrl == repo }) {
            repo = model.repositories.first?.cloneUrl ?? repo
        }
        if !candidates.contains(where: { $0.id == workspaceID }) {
            workspaceID = candidates.first?.id ?? ""
        }
        if candidates.isEmpty { target = "new" }
    }

    private func start() {
        guard canStart else { return }
        busy = true
        error = nil
        let chosenWorkspace = target == "existing" ? candidates.first { $0.id == workspaceID } : nil
        let chosenRepo = target == "new" ? repo.trimmingCharacters(in: .whitespaces) : nil
        Task {
            defer { busy = false }
            do {
                try await model.start(repo: chosenRepo, workspace: chosenWorkspace, agent: agent, task: task)
                task = ""
            } catch {
                self.error = error.localizedDescription
            }
        }
    }
}
