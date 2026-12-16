import { useState } from "react";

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
const startChoices = [
  { value: "claude", label: "Claude Code · terminal", mode: "terminal", agent: "claude", baseImage: "docker/sandbox-templates:claude-code" },
  { value: "opencode-web", label: "Agent chat · OpenCode", mode: "opencode-web", agent: "opencode", baseImage: "docker/sandbox-templates:opencode" },
  { value: "opencode", label: "OpenCode · terminal", mode: "terminal", agent: "opencode", baseImage: "docker/sandbox-templates:opencode" },
  { value: "codex", label: "Codex · terminal", mode: "terminal", agent: "codex", baseImage: "docker/sandbox-templates:codex" },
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
