import {useEffect, useId, useRef, useState, useSyncExternalStore} from "react";
import {boundsWords, changeUnit, configNumber, formatSettingValue, openingNumber, unitChoices, type NumberDraft} from "./config-units";
import {changedElsewhereText, configSaveFailure, type ConfigEdit, type ConfigSettingsStore, type PluginSetting, type PluginSettingsSection} from "./config-settings";
import {useT} from "./i18n";
import {Alert, Button, Input, Select, Switch} from "./ui";
import {useSay, words} from "./words";

const webPlugin = "teamup.webui";
const localHosts = ["127.0.0.1", "::1", "localhost"];

export function PluginSettingsForm({id, pluginID, revision, section, store}: {
  id: string; pluginID: string; revision: string; section: PluginSettingsSection; store: ConfigSettingsStore;
}) {
  const t = useT();
  const view = useSyncExternalStore(store.subscribe, store.current, store.current);
  return <div id={id} className="plugin-form">
    {view.problemsPlugin === pluginID && view.problems.length > 0 && <ul role="alert" className="validation-error">
      {view.problems.map((problem, index) => <li key={index}>{problem}</li>)}
    </ul>}
    {section.entries.map(entry => <PluginSettingField key={entry.key} entry={entry} revision={revision}
      pluginID={pluginID} store={store} view={view} />)}
    <p className="hint">{t(pluginID === webPlugin ? "pluginSettings.webNextStart" : "pluginSettings.nextStart")}</p>
  </div>;
}

function displayUnit(entry: PluginSetting) {
  return entry.unit === "duration_ms" || entry.unit === "bytes" ? entry.unit : "count";
}

function fieldDraft(entry: PluginSetting): NumberDraft {
  return typeof entry.value === "number"
    ? openingNumber(entry.value, displayUnit(entry))
    : {number: entry.value == null ? "" : String(entry.value), factor: 1};
}

function allowsDecimal(entry: PluginSetting): boolean {
  return entry.kind === "number" && entry.unit === undefined;
}

function wireValue(entry: PluginSetting, draft: NumberDraft): string | number | boolean | undefined {
  if (entry.kind === "boolean") return draft.number === "true";
  if (entry.kind === "string") return draft.number;
  if (allowsDecimal(entry)) {
    const number = Number(draft.number);
    return draft.number.trim() && Number.isFinite(number) ? number : undefined;
  }
  return configNumber(draft, false, null);
}

function PluginSettingField({entry, revision, pluginID, store, view}: {
  entry: PluginSetting; revision: string; pluginID: string; store: ConfigSettingsStore;
  view: ReturnType<ConfigSettingsStore["current"]>;
}) {
  const t = useT();
  const say = useSay();
  const id = useId();
  const hint = `${id}-hint`;
  const warning = `${id}-warning`;
  const status = `${id}-status`;
  const [draft, setDraft] = useState<{input: NumberDraft; revision: string; saved: unknown}>();
  const [saved, setSaved] = useState(false);
  const [failure, setFailure] = useState<ReturnType<typeof configSaveFailure>>();
  const lastEdit = useRef<ConfigEdit>(undefined);
  const lastReload = useRef(view.reloadedPlugins);
  const busy = Boolean(view.saving || view.reloading);
  const saving = view.savingPlugin === pluginID && view.saving === entry.key;
  const dirty = draft !== undefined && wireValue(entry, draft.input) !== draft.saved;
  const input = draft && (dirty || draft.revision === revision) ? draft.input : fieldDraft(entry);
  const ownWrite = draft !== undefined && view.pluginWrite?.revision === revision && view.pluginWrite.previous === draft.revision
    && draft.saved === entry.value;
  const baseRevision = draft && !ownWrite ? draft.revision : revision;
  const changed = dirty && baseRevision !== revision;

  useEffect(() => {
    if (ownWrite) setDraft(current => current && {...current, revision});
  }, [ownWrite, revision]);
  useEffect(() => {
    const reload = view.reloadedPlugins;
    if (!reload || lastReload.current === reload) return;
    lastReload.current = reload;
    const confirmed = reload.plugin_settings?.[pluginID]?.entries.find(setting => setting.key === entry.key);
    if (!confirmed) return;
    setDraft(current => current && wireValue(confirmed, current.input) !== current.saved
      ? {...current, revision: reload.revision, saved: confirmed.value}
      : undefined);
    setFailure(undefined);
  }, [view.reloadedPlugins, pluginID, entry.key]);

  const publicHost = pluginID === webPlugin && entry.key === "listen_host" && !localHosts.includes(input.number);
  const unit = displayUnit(entry);
  const choices = unitChoices(unit);
  const decimal = allowsDecimal(entry);
  const describedBy = [hint, publicHost && warning, failure && status].filter(Boolean).join(" ");

  const edit = (input: NumberDraft) => {
    setDraft({input, revision: dirty ? baseRevision : revision, saved: dirty ? draft.saved : entry.value});
    setFailure(undefined);
    setSaved(false);
  };

  const submit = async (retry = false) => {
    if (!dirty || busy) return;
    const value = wireValue(entry, input);
    if (value === undefined) {
      setFailure({messages: [words(decimal ? "pluginSettings.enterNumber" : "config.wholeNumber")], problems: []});
      return;
    }
    const minimum = entry.minimum ?? null;
    const maximum = entry.maximum ?? null;
    if (typeof value === "number" && ((minimum !== null && value < minimum) || (maximum !== null && value > maximum))) {
      setFailure({messages: [boundsWords({unit, minimum, maximum})], problems: []});
      return;
    }
    const change = (retry && lastEdit.current) || {expected_revision: baseRevision, values: {[entry.key]: value}};
    lastEdit.current = change;
    setFailure(undefined);
    try {
      await store.save(change, pluginID);
      setDraft(undefined);
      setSaved(true);
    } catch (error) {
      setFailure(configSaveFailure(error, entry.key));
    }
  };

  const reloadField = async () => {
    await store.load();
    if (store.current().error) return;
    setDraft(undefined);
    setFailure(undefined);
    setSaved(false);
  };

  const defaultText = entry.kind === "other" ? undefined
    : entry.kind === "boolean" ? t(entry.default === true ? "pluginSettings.on" : "pluginSettings.off")
    : entry.default === "" ? t("pluginSettings.empty") : formatSettingValue(entry.default, unit);
  return <div className="plugin-field">
    {entry.kind === "other" ? <p className="plugin-field-label" dir="auto">{entry.title}</p> :
      <label className="plugin-field-label" htmlFor={id} dir="auto">{entry.title}</label>}
    {entry.kind === "other" ? <p className="hint italic">{t("pluginSettings.readOnly")}</p> :
      <form className="plugin-field-controls" noValidate onSubmit={event => {event.preventDefault(); void submit();}}>
        {entry.kind === "boolean"
          ? <Switch id={id} label={null} aria-label={entry.title} aria-describedby={describedBy}
              checked={input.number === "true"} disabled={saving} onChange={event => edit({number: String(event.target.checked), factor: 1})} />
          : <Input className="ui-input" id={id} dir="auto" aria-describedby={describedBy} aria-invalid={failure ? true : undefined}
              type={entry.kind === "string" ? "text" : "number"} step={decimal ? "any" : 1} value={input.number}
              readOnly={saving} onChange={event => edit({...input, number: event.target.value})} />}
        {choices.length > 0 && <Select aria-label={t("config.unitFor", {label: entry.title})} value={input.factor}
          disabled={saving} onChange={event => edit(changeUnit(input, Number(event.target.value)))}>
          {choices.map(choice => <option key={choice.factor} value={choice.factor}>{choice.label}</option>)}
        </Select>}
        {dirty && <Button type="submit" disabled={busy}>{t(saving ? "config.saving" : "config.save")}</Button>}
      </form>}
    {publicHost && <p id={warning} className="plugin-field-warning"><span aria-hidden="true">⚠ </span>{t("pluginSettings.publicHost")}</p>}
    <p className="plugin-field-saved" role="status">{saved && t("pluginSettings.saved")}</p>
    {changed && !saving && !view.reloading && <Alert tone="warning" title={changedElsewhereText()}
      detail={<Button variant="outline" disabled={busy} onClick={() => void reloadField()}>{t("config.reload")}</Button>} />}
    {failure && <div id={status} role="alert" className="validation-error">
      {failure.messages.map((line, index) => <p key={index}>{say(line)}</p>)}
      {failure.action && <Button variant="outline" disabled={busy}
        onClick={() => failure.action === "reload" ? void store.reload() : void submit(true)}>
        {t(failure.action === "reload" ? "config.reload" : "config.retry")}
      </Button>}
    </div>}
    <p id={hint} className="hint"><bdi>{entry.description}</bdi>
      {defaultText !== undefined && <>{" "}{t("pluginSettings.default", {value: defaultText})}</>}
    </p>
  </div>;
}
