import {useState} from "react";
import {groupModels, rowName, type PickableModel} from "./model-picker";
import {Button, Input} from "./ui";
import {useT} from "./i18n";

/**
 * The list under the search box. `query` is what was typed: an empty result says so, and offers Clear, only when something
 * was typed. With no models at all there is nothing to say about a search.
 */
export function ModelPickerView({label, models, value, query, onQuery, onChange, defaultLabel}: {
  label: string; models: PickableModel[]; value: string; query: string; onQuery: (query: string) => void; onChange: (model: string) => void; defaultLabel?: string;
}) {
  const t = useT();
  // The current model stays visible even if the list no longer holds it, so a selection is never silently lost.
  const known = value === "" || models.some((entry) => entry.model === value);
  const all = known ? models : [{model: value}, ...models];
  const groups = groupModels(all, query);
  const typed = query.trim();
  return <div className="model-picker" role="group" aria-label={label}>
    <span className="model-picker-label" aria-hidden="true">{label}</span>
    <Input className="ui-input" type="search" aria-label={t("modelPicker.search", {label: label.toLowerCase()})} placeholder={t("modelPicker.searchPlaceholder")} value={query} onChange={(event) => onQuery(event.target.value)} />
    <div className="model-picker-list" role="listbox" aria-label={label}>
      {defaultLabel && !typed && <Button variant="ghost" type="button" role="option" aria-selected={value === ""} className="model-picker-row" onClick={() => onChange("")}>{defaultLabel}</Button>}
      {groups.map((group) => <div key={group.provider} role="group" aria-label={group.provider} className="model-picker-group">
        <div className="model-picker-heading" aria-hidden="true">{group.provider}</div>
        {group.rows.map((row) => <Button key={row.model} variant="ghost" type="button" role="option" aria-selected={value === row.model} aria-label={row.model}
          className="model-picker-row" onClick={() => onChange(row.model)}>{row.name}</Button>)}
      </div>)}
      {groups.length === 0 && typed && <p className="model-picker-empty" role="status">{t("modelPicker.noMatch", {query: typed})} <Button variant="outline" size="sm" type="button" onClick={() => onQuery("")}>{t("modelPicker.clear")}</Button></p>}
    </div>
    {value && <p className="model-picker-chosen" role="status">{t("modelPicker.selected", {name: rowName(all.find((entry) => entry.model === value) ?? {model: value})})}</p>}
  </div>;
}

/**
 * Choosing a model: a search box over a list grouped by provider. It replaces a flat drop-down of raw IDs, which could neither be
 * searched nor told apart when two providers offer a model of the same name. `defaultLabel` adds a first row for "no choice" (the
 * value ""), for an app that has a default model.
 */
export function ModelPicker(props: {label: string; models: PickableModel[]; value: string; onChange: (model: string) => void; defaultLabel?: string}) {
  const [query, setQuery] = useState("");
  return <ModelPickerView {...props} query={query} onQuery={setQuery} />;
}
