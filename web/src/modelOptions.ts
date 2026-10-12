export type ModelOption = {
  value: string;
  label: string;
  providerId?: string;
  providerName?: string;
};

export type ModelOptionGroup = {
  providerId: string;
  providerName: string;
  options: ModelOption[];
};

export function groupModelOptions(options: ModelOption[]): ModelOptionGroup[] {
  const groups = new Map<string, ModelOptionGroup>();
  for (const option of options) {
    const separator = option.label.indexOf(" · ");
    const providerId = option.providerId || option.value.split("/", 1)[0] || "default";
    const providerName = option.providerName || (separator < 0 ? providerId : option.label.slice(0, separator));
    const label = option.providerName ? option.label : separator < 0 ? option.label : option.label.slice(separator + 3);
    let group = groups.get(providerId);
    if (!group) {
      group = { providerId, providerName, options: [] };
      groups.set(providerId, group);
    } else if (option.providerName) {
      group.providerName = option.providerName;
    }
    group.options.push({ ...option, label });
  }
  return [...groups.values()];
}
