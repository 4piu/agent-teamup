import {t} from "./i18n";
/** One model the picker can offer: its full ID ("provider/name") and, when the manager gives one, a display name. */
export interface PickableModel { model: string; display_name?: string }

export interface ModelRow { model: string; name: string }
export interface ModelGroup { provider: string; rows: ModelRow[] }

const otherGroup = (): string => t("modelPicker.other");

/** The provider is the text before the first "/"; an ID without one belongs to "Other". */
export function providerOf(model: string): string {
  const slash = model.indexOf("/");
  return slash > 0 ? model.slice(0, slash) : otherGroup();
}

/** What a row shows: the model's own name without its provider prefix, or the manager's display name. */
export function rowName(entry: PickableModel): string {
  if (entry.display_name) return entry.display_name;
  const slash = entry.model.indexOf("/");
  return slash > 0 ? entry.model.slice(slash + 1) : entry.model;
}

const collator = new Intl.Collator("en", {sensitivity: "base", numeric: true});

/**
 * Models that match the typed text, grouped by provider (A to Z, "Other" last), each group A to Z by name. The text is matched,
 * ignoring case, against the full "provider/name" and the display name, so typing a provider or a part of a name both work.
 * Models of the same name under two providers both appear, each in its own group.
 */
export function groupModels(models: PickableModel[], query: string): ModelGroup[] {
  const words = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const groups = new Map<string, ModelRow[]>();
  for (const entry of models) {
    const haystack = `${entry.model} ${entry.display_name ?? ""}`.toLowerCase();
    if (!words.every((word) => haystack.includes(word))) continue;
    const provider = providerOf(entry.model);
    const rows = groups.get(provider) ?? [];
    if (!rows.some((row) => row.model === entry.model)) rows.push({model: entry.model, name: rowName(entry)});
    groups.set(provider, rows);
  }
  return [...groups.entries()]
    .sort(([left], [right]) => left === otherGroup() ? 1 : right === otherGroup() ? -1 : collator.compare(left, right))
    .map(([provider, rows]) => ({provider, rows: rows.sort((left, right) => collator.compare(left.name, right.name) || collator.compare(left.model, right.model))}));
}
