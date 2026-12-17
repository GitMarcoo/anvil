import SwiftUI

// Your workspaces and their sessions, newest activity first. Tapping a Claude
// Code one opens it in the Claude app; others open in the Dashboard tab.
@MainActor
struct WorkspacesView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openURL) private var openURL

    private var sorted: [AnvilWorkspace] {
        model.workspaces.sorted { ($0.lastActivityAt ?? $0.createdAt ?? "") > ($1.lastActivityAt ?? $1.createdAt ?? "") }
    }

    var body: some View {
        List {
            if let error = model.lastError {
                Text(error).foregroundStyle(.red).font(.callout)
            }
            if model.loaded && sorted.isEmpty {
                Text("No workspaces yet. Start one from the Start tab.").foregroundStyle(.secondary)
            }
            ForEach(sorted) { workspace in
                Section {
                    row(workspace: workspace, thread: nil)
                    ForEach(workspace.threads ?? []) { thread in
                        row(workspace: workspace, thread: thread)
                    }
                }
            }
        }
        .navigationTitle("Workspaces")
        .refreshable { await model.refresh() }
        .overlay { if !model.loaded { ProgressView() } }
    }

    private func row(workspace: AnvilWorkspace, thread: AnvilThread?) -> some View {
        let agent = model.agent(of: workspace, thread: thread)
        return Button {
            Task { await model.open(workspace: workspace.id, thread: thread?.id, agent: agent) { openURL($0) } }
        } label: {
            HStack(spacing: 12) {
                Circle().fill(color(for: thread == nil ? workspace.state : threadState(thread!))).frame(width: 8, height: 8)
                VStack(alignment: .leading, spacing: 2) {
                    Text(thread?.name ?? workspace.displayName).font(.body.weight(thread == nil ? .semibold : .regular)).lineLimit(1)
                    if thread == nil {
                        Text([workspace.repoName, workspace.agent.flatMap { Agent(rawValue: $0)?.label } ?? ""].filter { !$0.isEmpty }.joined(separator: " · "))
                            .font(.caption).foregroundStyle(.secondary)
                    }
                }
                Spacer()
                Text((thread == nil ? workspace.state : threadState(thread!)).rawValue)
                    .font(.caption).foregroundStyle(.secondary)
                if agent == Agent.claude.rawValue {
                    Image(systemName: "arrow.up.right.square").foregroundStyle(Color.anvilAccent)
                        .accessibilityLabel("Opens in the Claude app")
                }
            }
            .padding(.leading, thread == nil ? 0 : 20)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .contextMenu {
            if agent == Agent.claude.rawValue {
                Button("Open in Claude app", systemImage: "arrow.up.right.square") {
                    Task { await model.open(workspace: workspace.id, thread: thread?.id, agent: agent) { openURL($0) } }
                }
            }
            Button("Show in Dashboard", systemImage: "rectangle.on.rectangle") {
                model.showInDashboard(workspace: workspace.id, thread: thread?.id)
            }
        }
    }

    private func threadState(_ thread: AnvilThread) -> WorkspaceState {
        thread.state == "working" ? .working : thread.state == "idle" ? .active : .sleeping
    }

    private func color(for state: WorkspaceState) -> Color {
        switch state {
        case .needsYou: return .red
        case .working: return .anvilAccent
        case .active: return .green
        case .sleeping: return .gray
        }
    }
}
