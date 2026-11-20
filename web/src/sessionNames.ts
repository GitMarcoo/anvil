// Sessions are named after their conversation once it has a title. Until then,
// a short memorable name derived from the session id keeps sessions of the
// same repository apart at a glance.

const adjectives = ["Amber", "Brisk", "Cedar", "Coral", "Crisp", "Dusky", "Ember", "Fable", "Frost", "Gilded", "Hazel", "Indigo", "Ivory", "Jade", "Lunar", "Maple", "Misty", "Nimble", "Ochre", "Pine", "Quiet", "Rapid", "Russet", "Sable", "Silver", "Solar", "Swift", "Tidal", "Umber", "Velvet", "Willow", "Zephyr"];
const nouns = ["Anchor", "Badger", "Beacon", "Bison", "Comet", "Condor", "Delta", "Falcon", "Fern", "Fjord", "Garnet", "Harbor", "Heron", "Ibis", "Kestrel", "Lantern", "Lynx", "Meadow", "Otter", "Pebble", "Quartz", "Raven", "Ridge", "Sparrow", "Summit", "Thicket", "Topaz", "Tundra", "Vale", "Walrus", "Yarrow", "Zenith"];

function hash(value: string) {
  let h = 2166136261;
  for (let i = 0; i < value.length; i++) {
    h ^= value.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return h >>> 0;
}

export function memorableName(id: string) {
  const h = hash(id);
  return `${adjectives[h % adjectives.length]} ${nouns[Math.floor(h / adjectives.length) % nouns.length]}`;
}

export function repoShortName(repo?: string) {
  if (!repo) return "";
  const last = repo.replace(/\/+$/, "").split(/[/:]/).pop() || repo;
  return last.replace(/\.git$/, "");
}

// Titles that say nothing about the session: OpenCode defaults and the fixed
// "Anvil session" title older versions gave every chat.
const placeholderTitle = /^(New session|Child session|Anvil session)(\s+-\s+.*)?$/;

export function sessionDisplayName(session: { id: string; title?: string; repo?: string }) {
  const title = session.title?.trim();
  if (title && !placeholderTitle.test(title)) return title;
  const repo = repoShortName(session.repo);
  return repo ? `${repo} · ${memorableName(session.id)}` : memorableName(session.id);
}
