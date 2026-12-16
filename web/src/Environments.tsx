import { useEffect, useState } from "react";
import { TemplateForm, emptyDraft, templatesRequest, type Draft, type EnvRecipe, type WorkspaceTemplate } from "./WorkspaceTemplates";

type CatalogTool = { id: string; name: string; note: string };
type Catalog = { tools: CatalogTool[]; bases: Record<string, string>; buildsEnabled: boolean };
type BuildState = { status: string; log: string; error?: string };

export const environmentPrefillKey = "anvil.environmentPrefill";

function message(error: unknown) { return error instanceof Error ? error.message : String(error); }
const words = (text: string) => text.split(/[\s,]+/).map((item) => item.trim()).filter(Boolean);
const agentLabels: Record<string, string> = { claude: "Claude Code", opencode: "OpenCode (agent chat)", codex: "Codex", gemini: "Gemini CLI" };

type BuilderDraft = { name: string; description: string; agent: string; tools: string[]; apt: string; npm: string; pip: string; setup: string; guide: string; customDockerfile: boolean; dockerfile: string };

function draftFrom(env?: WorkspaceTemplate): BuilderDraft {
  const recipe = env?.recipe || {};
  return {
    name: env?.name || "", description: env?.description || "", agent: env?.agent || "claude", tools: recipe.tools || [],
    apt: (recipe.apt || []).join(" "), npm: (recipe.npm || []).join(" "), pip: (recipe.pip || []).join(" "), setup: recipe.setup || "",
    guide: env?.guide || "", customDockerfile: !!recipe.dockerfile, dockerfile: recipe.dockerfile || ""
  };
}

function recipeOf(draft: BuilderDraft): EnvRecipe {
  return { tools: draft.tools, apt: words(draft.apt), npm: words(draft.npm), pip: words(draft.pip), setup: draft.setup, dockerfile: draft.customDockerfile ? draft.dockerfile : "" };
}

function EnvironmentBuilder({ env, initial, catalog, onSaved, onCancel }: { env?: WorkspaceTemplate; initial?: BuilderDraft; catalog: Catalog; onSaved: (env: WorkspaceTemplate, build: boolean) => Promise<void>; onCancel: () => void }) {
  const [draft, setDraft] = useState<BuilderDraft>(initial || draftFrom(env));
  const [dockerfile, setDockerfile] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const set = (patch: Partial<BuilderDraft>) => setDraft((current) => ({ ...current, ...patch }));

  async function preview(regenerateGuide: boolean) {
    try {
      const result = await templatesRequest<{ dockerfile: string; guide: string }>("/environments/preview", { method: "POST", body: JSON.stringify({ agent: draft.agent, name: draft.name, recipe: recipeOf(draft), guide: draft.guide }) });
      setDockerfile(result.dockerfile);
      if (regenerateGuide) set({ guide: result.guide });
      setError("");
    } catch (previewError) { setError(message(previewError)); }
  }
  useEffect(() => { const timer = window.setTimeout(() => void preview(!draft.guide), 400); return () => window.clearTimeout(timer); }, [draft.agent, draft.tools.join(","), draft.apt, draft.npm, draft.pip, draft.setup, draft.customDockerfile]);

  async function save(build: boolean) {
    setBusy(true); setError("");
    try {
      const body = { name: draft.name, description: draft.description, agent: draft.agent, mode: draft.agent === "opencode" ? "opencode-web" : "terminal", kind: "recipe", recipe: recipeOf(draft), guide: draft.guide };
      const saved = await templatesRequest<WorkspaceTemplate>(env ? `/workspace-templates/${env.id}` : "/workspace-templates", { method: env ? "PUT" : "POST", body: JSON.stringify(body) });
      await onSaved(saved, build);
    } catch (saveError) { setError(message(saveError)); } finally { setBusy(false); }
  }

  return <form className="connection-form env-builder" onSubmit={(event) => { event.preventDefault(); void save(true); }}>
    <div className="env-builder-row">
      <label className="account-field">Name<input value={draft.name} maxLength={80} onChange={(event) => set({ name: event.target.value })} placeholder="Presentations" autoFocus /></label>
      <label className="account-field">Agent<select value={draft.agent} onChange={(event) => set({ agent: event.target.value })}>{Object.entries(agentLabels).map(([value, label]) => <option key={value} value={value}>{label}</option>)}</select></label>
    </div>
    <label className="account-field">Description (optional)<input value={draft.description} onChange={(event) => set({ description: event.target.value })} placeholder="Slides from Markdown, exported to PDF and PowerPoint" /></label>
    <fieldset className="env-tools"><legend>Tools</legend>
      {catalog.tools.map((tool) => <label key={tool.id} className="permission-row"><input type="checkbox" checked={draft.tools.includes(tool.id)} onChange={(event) => set({ tools: event.target.checked ? [...draft.tools, tool.id] : draft.tools.filter((item) => item !== tool.id) })} /><span>{tool.name}</span><small>{tool.note}</small></label>)}
    </fieldset>
    <div className="env-builder-row">
      <label className="account-field">apt packages<input value={draft.apt} onChange={(event) => set({ apt: event.target.value })} placeholder="fonts-inter jq" spellCheck={false} /></label>
      <label className="account-field">npm (global)<input value={draft.npm} onChange={(event) => set({ npm: event.target.value })} placeholder="@marp-team/marp-cli" spellCheck={false} /></label>
      <label className="account-field">pip<input value={draft.pip} onChange={(event) => set({ pip: event.target.value })} placeholder="python-pptx" spellCheck={false} /></label>
    </div>
    <label className="account-field">Setup script (optional, runs once while building, as root)<textarea rows={3} value={draft.setup} onChange={(event) => set({ setup: event.target.value })} placeholder="fc-cache -f" spellCheck={false} /></label>
    <label className="account-field env-guide">Agent guide <small>told to the agent in every workspace using this environment</small>
      <textarea rows={7} value={draft.guide} onChange={(event) => set({ guide: event.target.value })} spellCheck={false} />
    </label>
    <div><button type="button" className="system-text-button" onClick={() => void preview(true)}>Regenerate from tools (keeps your own lines)</button></div>
    <details className="env-advanced"><summary>Advanced: Dockerfile</summary>
      <label className="permission-row"><input type="checkbox" checked={draft.customDockerfile} onChange={(event) => set({ customDockerfile: event.target.checked, dockerfile: draft.dockerfile || dockerfile })} /><span>Write the Dockerfile by hand</span><small>replaces the generated one</small></label>
      {draft.customDockerfile
        ? <textarea rows={12} className="env-dockerfile" value={draft.dockerfile} onChange={(event) => set({ dockerfile: event.target.value })} spellCheck={false} />
        : <pre className="env-dockerfile">{dockerfile || "…"}</pre>}
    </details>
    {!catalog.buildsEnabled && <p className="settings-hint warning-hint">This server can’t build images (no Docker CLI on the Anvil host). You can save the recipe; builds need Docker installed.</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}
    <div className="connection-form-actions">
      <button type="button" onClick={onCancel}>Cancel</button>
      <button type="button" disabled={busy || !draft.name.trim()} onClick={() => void save(false)}>Save</button>
      <button type="submit" className="primary" disabled={busy || !draft.name.trim() || !catalog.buildsEnabled}>{busy ? "Saving…" : "Save and build"}</button>
    </div>
  </form>;
}

function BuildLog({ envId, onDone }: { envId: string; onDone: () => void }) {
  const [state, setState] = useState<BuildState | null>(null);
  useEffect(() => {
    let stopped = false;
    const poll = async () => {
      try {
        const result = await templatesRequest<BuildState>(`/workspace-templates/${envId}/build`);
        if (stopped) return;
        setState(result);
        if (result.status !== "building") { onDone(); return; }
      } catch { /* retry */ }
      if (!stopped) window.setTimeout(() => void poll(), 2000);
    };
    void poll();
    return () => { stopped = true; };
  }, [envId]);
  if (!state) return <p className="system-note loading-note"><span className="loader small" /> Loading the build log…</p>;
  return <div className="env-log">
    <div className="env-log-head"><span className={`status-dot ${state.status === "building" ? "creating" : state.status === "ready" ? "running" : "failed"}`} />{state.status === "building" ? "Building…" : state.status === "ready" ? "Built" : `Build failed${state.error ? `: ${state.error}` : ""}`}</div>
    <pre>{state.log || "Waiting for output…"}</pre>
  </div>;
}

// EnvironmentsPanel lists environments with their builder. As a page (the
// sidebar's Environments) it shows a card grid and opens the builder full width.
export function EnvironmentsPanel({ page = false }: { page?: boolean }) {
  const [envs, setEnvs] = useState<WorkspaceTemplate[]>([]);
  const [catalog, setCatalog] = useState<Catalog | null>(null);
  const [editing, setEditing] = useState<string | null>(null);
  const [prefill, setPrefill] = useState<BuilderDraft | undefined>();
  const [showLog, setShowLog] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  async function load() {
    try {
      const [list, cat] = await Promise.all([templatesRequest<{ templates: WorkspaceTemplate[] }>("/workspace-templates"), templatesRequest<Catalog>("/environments/catalog")]);
      setEnvs(list.templates); setCatalog(cat); setError("");
    } catch (loadError) { setError(message(loadError)); }
  }
  useEffect(() => {
    void load();
    try {
      const raw = window.sessionStorage.getItem(environmentPrefillKey);
      if (raw) { window.sessionStorage.removeItem(environmentPrefillKey); setPrefill({ ...draftFrom(), ...JSON.parse(raw) }); setEditing("new-recipe"); }
    } catch { /* storage unavailable */ }
  }, []);
  useEffect(() => { if (!notice) return; const timer = window.setTimeout(() => setNotice(""), 6000); return () => window.clearTimeout(timer); }, [notice]);

  async function startBuild(env: WorkspaceTemplate) {
    try { await templatesRequest(`/workspace-templates/${env.id}/build`, { method: "POST" }); setShowLog(env.id); await load(); } catch (buildError) { setError(message(buildError)); }
  }
  async function saveImage(id: string | null, draft: Draft) {
    try { await templatesRequest(id ? `/workspace-templates/${id}` : "/workspace-templates", { method: id ? "PUT" : "POST", body: JSON.stringify({ ...draft, kind: "image" }) }); setEditing(null); await load(); } catch (saveError) { setError(message(saveError)); }
  }
  async function remove(env: WorkspaceTemplate) {
    if (!window.confirm(`Delete the “${env.name}” environment? Workspaces already using it keep running.`)) return;
    try { await templatesRequest(`/workspace-templates/${env.id}`, { method: "DELETE" }); await load(); } catch (removeError) { setError(message(removeError)); }
  }
  const status = (env: WorkspaceTemplate) => env.kind !== "recipe" ? "Registry image" : env.buildStatus === "building" ? "Building…" : env.buildStatus === "failed" ? `Build failed${env.version ? ` · v${env.version} still usable` : ""}` : env.version ? `Ready · v${env.version}` : "Not built yet";
  const statusClass = (env: WorkspaceTemplate) => env.kind !== "recipe" ? "image" : env.buildStatus === "building" ? "building" : env.buildStatus === "failed" ? "failed" : env.version ? "ready" : "draft";
  const toolName = (id: string) => catalog?.tools.find((tool) => tool.id === id)?.name || id;
  const editingEnv = envs.find((env) => env.id === editing);

  if (page) {
    const onSavedRecipe = async (saved: WorkspaceTemplate, build: boolean) => { setEditing(null); setPrefill(undefined); await load(); if (build) await startBuild(saved); else setNotice(`Saved “${saved.name}”.${saved.version ? " Build it to use the changes." : ""}`); };
    return <section className="environments-page">
      <div className="schedules-header">
        <div><h1>{editing ? (editingEnv ? `Edit ${editingEnv.name}` : editing === "new-image" ? "Use a registry image" : "New environment") : "Environments"}</h1></div>
        <div className="schedules-header-actions">
          {editing ? <button type="button" onClick={() => { setEditing(null); setPrefill(undefined); }}>← All environments</button> : <>
            <button type="button" onClick={() => setEditing("new-image")}>Use a registry image</button>
            <button type="button" className="primary" onClick={() => setEditing("new-recipe")}>＋ New environment</button>
          </>}
        </div>
      </div>
      {notice && <p className="task-notice" role="status">{notice}</p>}
      {error && <p className="inline-error" role="alert">{error}</p>}
      {editing ? <div className="env-builder-page">
        {editing === "new-recipe" ? (catalog ? <EnvironmentBuilder initial={prefill} catalog={catalog} onCancel={() => { setEditing(null); setPrefill(undefined); }} onSaved={onSavedRecipe} /> : <p className="system-note loading-note"><span className="loader small" /> Loading tools…</p>)
          : editing === "new-image" ? <div className="settings-secret"><TemplateForm initial={emptyDraft} busy={false} onSave={(draft) => void saveImage(null, draft)} onCancel={() => setEditing(null)} /></div>
          : editingEnv?.kind === "recipe" && catalog ? <EnvironmentBuilder key={editingEnv.id} env={editingEnv} catalog={catalog} onCancel={() => setEditing(null)} onSaved={onSavedRecipe} />
          : editingEnv ? <div className="settings-secret"><TemplateForm initial={editingEnv} busy={false} onSave={(draft) => void saveImage(editingEnv.id, draft)} onCancel={() => setEditing(null)} /></div>
          : null}
      </div> : <>
        <p className="system-note">Pick an agent and the tools a kind of work needs; Anvil builds the image on this host and adds the environment’s agent guide to the agent’s instructions. You can also save a running workspace as an environment from its header.</p>
        <div className="env-grid">
          {envs.map((env) => <article className={`env-card${showLog === env.id ? " with-log" : ""}`} key={env.id}>
            <div className="env-card-head">
              <span className={`connection-mark kind-${env.kind === "recipe" ? "git" : "env"}`} aria-hidden="true">{env.name.slice(0, 1).toUpperCase()}</span>
              <div><strong>{env.name}</strong><small>{agentLabels[env.agent] || env.agent}</small></div>
              <span className={`env-status ${statusClass(env)}`}>{status(env)}</span>
            </div>
            {env.description && <p className="env-card-description">{env.description}</p>}
            {(env.recipe?.tools?.length || (env.installed && Object.keys(env.installed).length)) ? <div className="env-installed">
              {env.installed && Object.keys(env.installed).length > 0
                ? Object.entries(env.installed).map(([name, version]) => <code key={name}>{name} {version.replace(/^[^0-9v]*/, "").split(" ")[0]}</code>)
                : env.recipe?.tools?.map((tool) => <code key={tool}>{toolName(tool)}</code>)}
            </div> : env.image ? <code className="env-card-image">{env.image}</code> : null}
            <div className="env-card-actions">
              {env.kind === "recipe" && <button type="button" disabled={env.buildStatus === "building" || !catalog?.buildsEnabled} onClick={() => void startBuild(env)}>{env.version ? "Rebuild" : "Build"}</button>}
              {env.kind === "recipe" && (env.buildStatus || env.version) ? <button type="button" onClick={() => setShowLog(showLog === env.id ? "" : env.id)}>{showLog === env.id ? "Hide log" : "Log"}</button> : null}
              <button type="button" onClick={() => setEditing(env.id)}>Edit</button>
              <button type="button" className="danger" onClick={() => void remove(env)}>Delete</button>
            </div>
            {showLog === env.id && <BuildLog envId={env.id} onDone={() => void load()} />}
          </article>)}
          <button type="button" className="env-card env-card-new" onClick={() => setEditing("new-recipe")}><span aria-hidden="true">＋</span><strong>New environment</strong><small>Choose an agent and tools; Anvil builds the image.</small></button>
        </div>
      </>}
    </section>;
  }

  return <section className="system-panel" aria-labelledby="environments-title">
    <div className="system-panel-heading"><h2 id="environments-title">Environments</h2><span>Prepared setups your workspaces start from</span></div>
    <p className="system-note">Pick an agent and the tools a kind of work needs; Anvil builds the image on this host and adds the environment’s agent guide to the agent’s instructions. Or use an image from a registry. You can also save a running workspace as an environment from its ⋯ menu.</p>
    {notice && <p className="task-notice" role="status">{notice}</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}
    <div className="settings-secrets">
      {envs.map((env) => editing === env.id
        ? (env.kind === "recipe" && catalog
          ? <EnvironmentBuilder key={env.id} env={env} catalog={catalog} onCancel={() => setEditing(null)} onSaved={async (saved, build) => { setEditing(null); await load(); if (build) await startBuild(saved); else setNotice("Saved. Build it to use the changes."); }} />
          : <div className="settings-secret" key={env.id}><TemplateForm initial={env} busy={false} onSave={(draft) => void saveImage(env.id, draft)} onCancel={() => setEditing(null)} /></div>)
        : <div className="settings-secret" key={env.id}>
          <div className="settings-secret-main">
            <span className={`connection-mark kind-${env.kind === "recipe" ? "git" : "env"}`} aria-hidden="true">{env.name.slice(0, 1).toUpperCase()}</span>
            <div><strong>{env.name}</strong>
              <small>{agentLabels[env.agent] || env.agent} · {status(env)}{env.image ? <> · <code>{env.image}</code></> : null}</small>
              {env.installed && Object.keys(env.installed).length > 0 && <small className="env-installed">{Object.entries(env.installed).map(([name, version]) => <code key={name}>{name} {version.replace(/^[^0-9v]*/, "").split(" ")[0]}</code>)}</small>}
              {env.description && <small>{env.description}</small>}
            </div>
            <div className="settings-secret-actions">
              {env.kind === "recipe" && <button type="button" disabled={env.buildStatus === "building" || !catalog?.buildsEnabled} onClick={() => void startBuild(env)}>{env.version ? "Rebuild" : "Build"}</button>}
              {env.kind === "recipe" && (env.buildStatus || env.version) ? <button type="button" onClick={() => setShowLog(showLog === env.id ? "" : env.id)}>Log</button> : null}
              <button type="button" onClick={() => setEditing(env.id)}>Edit</button>
              <button type="button" className="danger" onClick={() => void remove(env)}>Delete</button>
            </div>
          </div>
          {showLog === env.id && <BuildLog envId={env.id} onDone={() => void load()} />}
        </div>)}
      {editing === "new-recipe" && catalog && <EnvironmentBuilder initial={prefill} catalog={catalog} onCancel={() => { setEditing(null); setPrefill(undefined); }} onSaved={async (saved, build) => { setEditing(null); setPrefill(undefined); await load(); if (build) await startBuild(saved); else setNotice(`Saved “${saved.name}”.`); }} />}
      {editing === "new-image" && <div className="settings-secret"><TemplateForm initial={emptyDraft} busy={false} onSave={(draft) => void saveImage(null, draft)} onCancel={() => setEditing(null)} /></div>}
    </div>
    {!editing?.startsWith("new") && <div className="env-actions">
      <button type="button" className="system-text-button" onClick={() => setEditing("new-recipe")}>+ New environment</button>
      <button type="button" className="system-text-button" onClick={() => setEditing("new-image")}>+ Use a registry image</button>
    </div>}
  </section>;
}
