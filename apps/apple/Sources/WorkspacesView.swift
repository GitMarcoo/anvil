import SwiftUI

// Your workspaces and their sessions, newest activity first. Tapping one opens
// it in the Dashboard tab.
@MainActor
struct WorkspacesView: View {
    @Environment(AppModel.self) private var model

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
        Button {
            model.openTarget = DashboardTarget(workspace: workspace.id, thread: thread?.id)
            model.tab = .dashboard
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
            }
            .padding(.leading, thread == nil ? 0 : 20)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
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
