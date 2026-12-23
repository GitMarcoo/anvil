import { useEffect, useState } from "react";
import { authRequest } from "./Auth";

// The model and effort your Claude Code agents use, in workspaces (at every
// start) and in tasks, unless a workspace or task says otherwise.

type Preferences = { model: string; effort: string };

const models = [
  { value: "claude-opus-5-6", label: "Opus 5.6" },
  { value: "claude-opus-5-5", label: "Opus 5.5" },
  { value: "claude-sonnet-5-5", label: "Sonnet 5.5" },
  { value: "claude-haiku-5-5", label: "Haiku 5.5" },
  { value: "claude-fable-5-2", label: "Fable 5.2" },
  { value: "", label: "Claude Code's default" },
];
const efforts = [
  { value: "low", label: "Low" }, { value: "medium", label: "Medium" }, { value: "high", label: "High" },
  { value: "xhigh", label: "Extra high" }, { value: "max", label: "Max" }, { value: "", label: "The model's default" },
];

export function ClaudeDefaults() {
  const [prefs, setPrefs] = useState<Preferences | null>(null);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState("");
  useEffect(() => { authRequest<Preferences>("/me/claude").then(setPrefs).catch((loadError) => setError(String(loadError instanceof Error ? loadError.message : loadError))); }, []);
  async function save(change: Partial<Preferences>) {
    setError(""); setSaved("");
    try {
      setPrefs(await authRequest<Preferences>("/me/claude", { method: "PUT", body: JSON.stringify(change) }));
      setSaved("Saved. Agents use it from their next start.");
    } catch (saveError) { setError(saveError instanceof Error ? saveError.message : String(saveError)); }
  }
  const options = prefs && !models.some((model) => model.value === prefs.model) ? [{ value: prefs.model, label: prefs.model }, ...models] : models;
  return <div className="settings-secret claude-defaults">
    <div className="settings-secret-main"><div><strong>Model and effort</strong><small>For your Claude Code agents in workspaces and tasks, unless one says otherwise. Applies from an agent's next start.</small></div></div>
    <div className="claude-defaults-fields">
      <label>Model<select value={prefs?.model ?? ""} disabled={!prefs} onChange={(event) => void save({ model: event.target.value })}>{options.map((model) => <option key={model.value} value={model.value}>{model.label}</option>)}</select></label>
      <label>Effort<select value={prefs?.effort ?? ""} disabled={!prefs} onChange={(event) => void save({ effort: event.target.value })}>{efforts.map((effort) => <option key={effort.value} value={effort.value}>{effort.label}</option>)}</select></label>
    </div>
    {saved && <p className="settings-hint" role="status">{saved}</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}
  </div>;
}
