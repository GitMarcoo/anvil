import React, { useEffect, useMemo, useRef, useState } from "react";

export type RepositoryOption = {
  fullName: string;
  cloneUrl: string;
  htmlUrl?: string;
  source?: string;
  provider?: string;
};

export type RepositoryWarning = { source: string; message: string };

const providerLabels: Record<string, string> = { forgejo: "Forgejo", gitea: "Gitea", github: "GitHub", gitlab: "GitLab" };

type Group = { source: string; provider?: string; namespaces: { namespace: string; repos: RepositoryOption[] }[] };

// groupRepositories groups by host, then by namespace (owner, or a GitLab
// group with its subgroups, such as team/backend).
function groupRepositories(repositories: RepositoryOption[]): Group[] {
  const groups = new Map<string, Group>();
  for (const repository of repositories) {
    const source = repository.source || "Other";
    let group = groups.get(source);
    if (!group) groups.set(source, group = { source, provider: repository.provider, namespaces: [] });
    const cut = repository.fullName.lastIndexOf("/");
    const namespace = cut > 0 ? repository.fullName.slice(0, cut) : "";
    let entry = group.namespaces.find((item) => item.namespace === namespace);
    if (!entry) group.namespaces.push(entry = { namespace, repos: [] });
    entry.repos.push(repository);
  }
  const sorted = [...groups.values()].sort((a, b) => a.source.localeCompare(b.source));
  for (const group of sorted) {
    group.namespaces.sort((a, b) => a.namespace.localeCompare(b.namespace));
    for (const entry of group.namespaces) entry.repos.sort((a, b) => a.fullName.localeCompare(b.fullName));
  }
  return sorted;
}

function shortName(repository: RepositoryOption) {
  return repository.fullName.slice(repository.fullName.lastIndexOf("/") + 1);
}

export function RepositoryPicker({ id, repositories, value, onChange }: {
  id?: string;
  repositories: RepositoryOption[];
  value: string;
  onChange: (cloneUrl: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const rootRef = useRef<HTMLDivElement>(null);
  const searchRef = useRef<HTMLInputElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const selected = repositories.find((repository) => repository.cloneUrl === value);

  const groups = useMemo(() => {
    const needle = query.trim().toLowerCase();
    return groupRepositories(needle ? repositories.filter((repository) => `${repository.source || ""} ${repository.fullName}`.toLowerCase().includes(needle)) : repositories);
  }, [repositories, query]);
  // Keyboard navigation walks the repositories in the order they are shown.
  const flat = useMemo(() => groups.flatMap((group) => group.namespaces.flatMap((entry) => entry.repos)), [groups]);

  useEffect(() => {
    if (!open) return;
    setActive(Math.max(0, flat.findIndex((repository) => repository.cloneUrl === value)));
    searchRef.current?.focus();
    const close = (event: MouseEvent) => { if (!rootRef.current?.contains(event.target as Node)) setOpen(false); };
    document.addEventListener("mousedown", close);
    return () => document.removeEventListener("mousedown", close);
  }, [open]);

  useEffect(() => { setActive(0); }, [query]);

  useEffect(() => {
    listRef.current?.querySelector<HTMLElement>(`[data-index="${active}"]`)?.scrollIntoView({ block: "nearest" });
  }, [active, open]);

  function choose(repository: RepositoryOption) {
    onChange(repository.cloneUrl);
    setOpen(false);
    setQuery("");
  }

  function onKeyDown(event: React.KeyboardEvent) {
    if (event.key === "ArrowDown") { event.preventDefault(); setActive((index) => Math.min(flat.length - 1, index + 1)); }
    else if (event.key === "ArrowUp") { event.preventDefault(); setActive((index) => Math.max(0, index - 1)); }
    else if (event.key === "Enter") { event.preventDefault(); if (flat[active]) choose(flat[active]); }
    else if (event.key === "Escape") { event.preventDefault(); event.stopPropagation(); setOpen(false); }
  }

  let index = -1;
  return (
    <div className="repo-picker" ref={rootRef}>
      <button id={id} type="button" className="repo-picker-trigger" aria-haspopup="listbox" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
        <span className="repo-picker-value">
          <strong>{selected ? selected.fullName : value || "Choose a repository"}</strong>
          {selected?.source && <small>{providerLabels[selected.provider || ""] || selected.provider} · {selected.source}</small>}
        </span>
        <span className="repo-picker-chevron" aria-hidden="true">▾</span>
      </button>
      {open && <div className="repo-picker-panel" onKeyDown={onKeyDown}>
        <input ref={searchRef} type="search" value={query} onChange={(event) => setQuery(event.target.value)} placeholder="Search repositories" aria-label="Search repositories" aria-controls={id ? `${id}-list` : undefined} />
        <div className="repo-picker-list" role="listbox" id={id ? `${id}-list` : undefined} ref={listRef}>
          {flat.length === 0 && <div className="repo-picker-empty">No repositories match “{query}”.</div>}
          {groups.map((group) => <div className="repo-picker-group" key={group.source}>
            <div className="repo-picker-source"><span>{group.source}</span>{group.provider && <i>{providerLabels[group.provider] || group.provider}</i>}</div>
            {group.namespaces.map((entry) => <div className="repo-picker-namespace" key={entry.namespace} role="group" aria-label={`${group.source} ${entry.namespace}`}>
              {entry.namespace && <div className="repo-picker-namespace-label">{entry.namespace.split("/").join(" / ")}</div>}
              {entry.repos.map((repository) => {
                index += 1;
                const itemIndex = index;
                return <button type="button" role="option" key={repository.cloneUrl} data-index={itemIndex} aria-selected={repository.cloneUrl === value} className={`repo-picker-option${itemIndex === active ? " active" : ""}${repository.cloneUrl === value ? " selected" : ""}`} onMouseEnter={() => setActive(itemIndex)} onClick={() => choose(repository)}>{shortName(repository)}</button>;
              })}
            </div>)}
          </div>)}
        </div>
      </div>}
    </div>
  );
}
