import { useEffect, useState } from "react";

export type EnvRecipe = { base?: string; tools?: string[]; apt?: string[]; npm?: string[]; pip?: string[]; setup?: string; dockerfile?: string };

export type WorkspaceTemplate = {
  id: string;
  name: string;
  description?: string;
  image: string;
  mode: "opencode-web" | "terminal";
  agent: string;
  repo?: string;
  baseBranch?: string;
  kind?: "image" | "recipe";
  recipe?: EnvRecipe;
  guide?: string;
  version?: number;
  buildStatus?: "building" | "ready" | "failed" | "";
  buildError?: string;
  builtAt?: string;
  installed?: Record<string, string>;
};

export type Draft = Omit<WorkspaceTemplate, "id">;

export const emptyDraft: Draft = { name: "", description: "", image: "", mode: "terminal", agent: "claude", repo: "", baseBranch: "" };

// The "Start with" choices, matching the new-workspace dialog.
export const startChoices = [
  { value: "claude", label: "Claude Code · terminal", mode: "terminal", agent: "claude", baseImage: "docker/sandbox-templates:claude-code" },
  { value: "opencode-web", label: "Agent chat · OpenCode", mode: "opencode-web", agent: "opencode", baseImage: "docker/sandbox-templates:opencode" },
  { value: "opencode", label: "OpenCode · terminal", mode: "terminal", agent: "opencode", baseImage: "docker/sandbox-templates:opencode" },
  { value: "gemini", label: "Gemini CLI · terminal", mode: "terminal", agent: "gemini", baseImage: "docker/sandbox-templates:gemini" }
] as const;

export function startChoiceFor(mode: string, agent: string) {
  return startChoices.find((choice) => mode === "opencode-web" ? choice.mode === "opencode-web" : choice.mode === "terminal" && choice.agent === agent) || startChoices[0];
}

export async function templatesRequest<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body) headers.set("Content-Type", "application/json");
  const response = await fetch(path, { ...init, headers, signal: AbortSignal.timeout(30000) });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain-text error */ }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return (text ? JSON.parse(text) : undefined) as T;
}

export async function loadWorkspaceTemplates(): Promise<WorkspaceTemplate[]> {
  const result = await templatesRequest<{ templates: WorkspaceTemplate[] }>("/workspace-templates");
  return result.templates || [];
}

export function TemplateForm({ initial, busy, onSave, onCancel }: { initial: Draft; busy: boolean; onSave: (draft: Draft) => void; onCancel: () => void }) {
  const [draft, setDraft] = useState<Draft>(initial);
  const choice = startChoiceFor(draft.mode, draft.agent);
  const set = (patch: Partial<Draft>) => setDraft((current) => ({ ...current, ...patch }));
  return <form className="template-form" onSubmit={(event) => { event.preventDefault(); onSave(draft); }}>
    <label>Name<input value={draft.name} maxLength={80} onChange={(event) => set({ name: event.target.value })} placeholder="Presentations" autoFocus /></label>
    <label>Start with<select value={choice.value} onChange={(event) => { const next = startChoices.find((item) => item.value === event.target.value)!; set({ mode: next.mode, agent: next.agent }); }}>{startChoices.map((item) => <option key={item.value} value={item.value}>{item.label}</option>)}</select></label>
    <label className="template-form-wide">Sandbox image<input value={draft.image} onChange={(event) => set({ image: event.target.value })} placeholder={`docker.io/you/anvil-slides:v1 (extends ${choice.baseImage})`} spellCheck={false} /></label>
    <label className="template-form-wide">Description (optional)<input value={draft.description || ""} onChange={(event) => set({ description: event.target.value })} placeholder="Marp, LibreOffice and python-pptx preinstalled" /></label>
    <label>Repository (optional)<input value={draft.repo || ""} onChange={(event) => set({ repo: event.target.value })} placeholder="Pre-selects this repository" spellCheck={false} /></label>
    <label>Branch (optional)<input value={draft.baseBranch || ""} onChange={(event) => set({ baseBranch: event.target.value })} placeholder="Repository default branch" spellCheck={false} /></label>
    <div className="template-form-actions">
      <button type="button" disabled={busy} onClick={onCancel}>Cancel</button>
      <button type="submit" className="primary" disabled={busy || !draft.name.trim() || !draft.image.trim()}>{busy ? "Saving…" : "Save template"}</button>
    </div>
  </form>;
}

export function WorkspaceTemplatesPanel() {
  const [templates, setTemplates] = useState<WorkspaceTemplate[]>([]);
  const [loading, setLoading] = useState(true);
  const [editing, setEditing] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function refresh() {
    try {
      setTemplates(await loadWorkspaceTemplates());
      setError("");
    } catch (loadError) {
      setError(loadError instanceof Error ? loadError.message : String(loadError));
    } finally { setLoading(false); }
  }

  useEffect(() => { void refresh(); }, []);

  async function save(id: string | null, draft: Draft) {
    setBusy(true); setError("");
    try {
      await templatesRequest(id ? `/workspace-templates/${id}` : "/workspace-templates", { method: id ? "PUT" : "POST", body: JSON.stringify(draft) });
      setEditing(null);
      await refresh();
    } catch (saveError) {
      setError(saveError instanceof Error ? saveError.message : String(saveError));
    } finally { setBusy(false); }
  }

  async function remove(template: WorkspaceTemplate) {
    if (!window.confirm(`Delete the “${template.name}” template? Existing workspaces keep running with their image.`)) return;
    setBusy(true); setError("");
    try {
      await templatesRequest(`/workspace-templates/${template.id}`, { method: "DELETE" });
      await refresh();
    } catch (removeError) {
      setError(removeError instanceof Error ? removeError.message : String(removeError));
    } finally { setBusy(false); }
  }

  return <section className="system-panel" aria-labelledby="templates-title">
    <div className="system-panel-heading"><h2 id="templates-title">Workspace templates</h2><span>Offered when creating a workspace</span></div>
    <p className="system-note">A template starts a workspace from your own sandbox image, for example one with slide tooling for presentations. Build the image <code>FROM</code> the agent’s Docker Sandboxes template (such as <code>docker/sandbox-templates:claude-code</code>) and push it to a registry the Anvil host can pull from.</p>
    {loading && <p className="system-note loading-note"><span className="loader small" /> Loading templates…</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}
    <div className="settings-secrets">
      {templates.map((template) => editing === template.id
        ? <div className="settings-secret" key={template.id}><TemplateForm initial={template} busy={busy} onSave={(draft) => void save(template.id, draft)} onCancel={() => setEditing(null)} /></div>
        : <div className="settings-secret" key={template.id}>
          <div className="settings-secret-main">
            <span className="template-mark" aria-hidden="true">▣</span>
            <div><strong>{template.name}</strong><small>{startChoiceFor(template.mode, template.agent).label} · <code>{template.image}</code></small>{template.description && <small>{template.description}</small>}</div>
            <div className="settings-secret-actions">
              <button type="button" disabled={busy} onClick={() => setEditing(template.id)}>Edit</button>
              <button type="button" className="danger" disabled={busy} onClick={() => void remove(template)}>Delete</button>
            </div>
          </div>
        </div>)}
      {editing === "new" && <div className="settings-secret"><TemplateForm initial={emptyDraft} busy={busy} onSave={(draft) => void save(null, draft)} onCancel={() => setEditing(null)} /></div>}
    </div>
    {editing !== "new" && <button type="button" className="system-text-button" disabled={busy} onClick={() => setEditing("new")}>+ Add template</button>}
  </section>;
}
