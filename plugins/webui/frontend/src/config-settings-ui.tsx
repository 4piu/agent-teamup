import {useEffect, useId, useRef, useState, useSyncExternalStore, type ReactNode} from "react";
import type {ConfigDocument, ConfigEntry} from "./config-settings";
import {changedElsewhereText, configSaveFailure, type ConfigEdit, type ConfigFailure, type ConfigSettingsStore} from "./config-settings";
import {IconButton} from "./icons";
import {hasKey, useT} from "./i18n";
import {useSay, words} from "./words";
import {Alert, Button, FormDisclosure, FormRow, FormSection, Input, Select, Switch} from "./ui";

import {boundsWords, changeUnit, configNumber, formatSettingValue, openingNumber, unitChoices} from "./config-units";

// Page tips supplement the room catalog. A null tip omits help for that key.
const settingTips: Partial<Record<string, string | null>> = {
  display_name: "config.tip.display_name",
  on_demand: "config.tip.on_demand",
  idle_timeout_ms: null,
  allow_dismissed_rejoin: "config.tip.allow_dismissed_rejoin",
  max_message_bytes: null,
  land_message_count: "config.tip.land_message_count",
  excerpt_bytes: "config.tip.excerpt_bytes",
  max_tool_result_bytes: null,
  normal_delay_ms: "config.tip.normal_delay_ms",
  low_delay_ms: "config.tip.low_delay_ms",
  fetch_interval_ms: null,
  max_attachment_bytes: null,
  max_message_attachments: null,
  attachments_warn_bytes: "config.tip.attachments_warn_bytes",
  usage_warn_percent: "config.tip.usage_warn_percent",
  log_max_bytes: null,
  log_keep: null,
  backup_keep: "config.tip.backup_keep",
  connection_timeout_ms: null,
  dormant_probe_interval_ms: null,
  event_batch_window_ms: null,
  event_retention_ms: "config.tip.event_retention_ms",
  max_replay_events: "config.tip.max_replay_events",
  idempotency_ttl_ms: null,
  service_change_rate_per_s: null,
  service_change_burst: null,
  format_version: null,
};

const limitResumeChoices = ["always", "mail", "never"] as const;

const draftValue = (entry: ConfigEntry): string => entry.saved === null ? "" : typeof entry.saved === "string" ? entry.saved : String(entry.saved);

export function ConfigReload({store}: {store: ConfigSettingsStore}) {
  const t = useT();
  const say = useSay();
  const view = useSyncExternalStore(store.subscribe,store.current,store.current);
  useEffect(()=>{
    // CF-2: Settings reads the configuration when it opens, and again when the person comes back to the tab or window while it is open
    // (files are edited outside the page). Focus and visibility often arrive together: one read serves both.
    void store.load();
    let pending: ReturnType<typeof setTimeout> | undefined;
    const back = () => {
      if (document.visibilityState !== "visible" || pending !== undefined) return;
      pending = setTimeout(() => {pending = undefined; void store.load();}, 0);
    };
    window.addEventListener("focus",back);document.addEventListener("visibilitychange",back);
    return ()=>{clearTimeout(pending);window.removeEventListener("focus",back);document.removeEventListener("visibilitychange",back);};
  },[store]);
  return <div className="config-toolbar">
    {view.error && <Alert className="config-read-error" tone="error" title={say(view.error)} action={{label:t("config.retry"),onClick:()=>void store.load()}}/>}
    {view.reloadText && <div className="config-reload-result" role="status" tabIndex={0}><p>{say(view.reloadText)}</p>{view.reloadProblems?.map((line,index)=><p key={index}>{line}</p>)}</div>}
    <IconButton icon={view.reloading ? "spinner" : "refresh"} label={t("config.reloadSettings")} disabled={!!view.saving || view.reloading || view.document?.files_edited !== true} onClick={()=>void store.reload()} />
  </div>;
}

export function ConfigSettings({store, roomInstructions, restartControl}: {
  store: ConfigSettingsStore; roomInstructions?: ReactNode; restartControl?: ReactNode;
}) {
  const t = useT();
  const say = useSay();
  const view = useSyncExternalStore(store.subscribe, store.current, store.current);
  useEffect(() => { store.ensure(); }, [store]);
  const document = view.document;
  const root = useRef<HTMLDivElement>(null);
  const advancedID = useId();
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const rows = (group: ConfigEntry["group"]) => document?.entries.filter(entry => entry.group === group)
    .map(entry => <ConfigEntryField key={entry.key} entry={entry} document={document} store={store} />);
  const advanced = rows("advanced");
  return <div className="config-settings" ref={root}>
    {view.error && <Alert tone="error" title={say(view.error)} action={{label: t("config.retry"), onClick: () => void store.load()}} />}
    {[...(document?.problems ?? []), ...view.problems].map((line, index) => <p className="validation-error" role="alert" key={index}>{line}</p>)}
    {!document && !view.error && <p role="status">{t("config.loading")}</p>}
    {(document || restartControl) && <FormSection>{rows("room")}{restartControl}{document && roomInstructions}</FormSection>}
    {document && <>
      <FormSection title={t("config.messagesDelivery")}>{rows("messages")}{rows("delivery")}</FormSection>
      <FormSection title={t("config.attachmentsUsage")}>{rows("attachments")}{rows("usage")}</FormSection>
      <FormSection title={t("config.logsBackups")}>{rows("logs_and_backups")}</FormSection>
      <FormSection>
        <FormDisclosure label={t("config.advanced")} expanded={advancedOpen} controls={advancedID} onToggle={() => setAdvancedOpen(open => !open)}
          help={t("config.advancedHelp")} />
        <div id={advancedID} className="ui-form-subrows" hidden={!advancedOpen}>{advanced}</div>
      </FormSection>
    </>}
  </div>;
}

export function ConfigEntryField({entry, document, store}: {entry: ConfigEntry; document: ConfigDocument; store: ConfigSettingsStore}) {
  const t = useT();
  const say = useSay();
  const view = useSyncExternalStore(store.subscribe,store.current,store.current);
  const [base,setBase] = useState({entry,revision:document.revision});
  const initial = (entry: ConfigEntry) => typeof entry.saved === "number" ? openingNumber(entry.saved === entry.never_value ? 0 : entry.saved,entry.unit) : {number:draftValue(entry),factor:1};
  const [draft,setDraft] = useState(()=>initial(entry).number);
  const [factor,setFactor] = useState(()=>initial(entry).factor);
  const [never,setNever] = useState(entry.never_value !== null && entry.saved === entry.never_value);
  const resetDraft = (entry: ConfigEntry) => {const value=initial(entry);setDraft(value.number);setFactor(value.factor);setNever(entry.never_value !== null && entry.saved===entry.never_value);};
  const numeric = typeof entry.default === "number";
  const draftWire = numeric ? configNumber({number:draft,factor},never,entry.never_value) : typeof entry.default === "boolean" ? draft === "true" : draft === "" ? (entry.default === null ? null : "") : draft;
  const [failure,setFailure] = useState<ConfigFailure>();
  const [saved,setSaved] = useState(false);
  const lastEdit = useRef<ConfigEdit>(undefined);
  const dirty = draftWire !== base.entry.saved;
  const saving = view.saving === entry.key;
  const currentDraft = draft;
  const changed = dirty && document.revision !== base.revision;
  const id = useId();
  const reloaded = useRef(view.reloadVersion);
  useEffect(()=>{
    if (reloaded.current === view.reloadVersion) return;
    reloaded.current = view.reloadVersion;
    setBase({entry,revision:document.revision});setFailure(undefined);
  },[view.reloadVersion,entry,document.revision]);
  useEffect(()=>{
    if (!dirty && !saving && document.revision !== base.revision) {setBase({entry,revision:document.revision});resetDraft(entry);}
  },[dirty,saving,entry,document.revision,base.revision]);
  useEffect(()=>{if (!saved) return;const timer = window.setTimeout(()=>setSaved(false),3000);return ()=>window.clearTimeout(timer);},[saved]);
  const submit = async (retry = false) => {
    if (!dirty || view.saving || view.reloading) return;
    if (entry.key === "display_name" && draft !== "" && ([...draft].length > 128 || /[\p{Cc}]/u.test(draft))) {
      setFailure({messages:[words("config.displayNameInvalid")],problems:[]});return;
    }
    const value = draftWire;
    if (numeric && value === undefined) {setFailure({messages:[words("config.wholeNumber")],problems:[]});return;}
    if (typeof value === "number" && value !== entry.never_value && ((entry.minimum !== null && value < entry.minimum) || (entry.maximum !== null && value > entry.maximum))) {
      setFailure({messages:[boundsWords(entry)],problems:[]});return;
    }
    const edit = retry && lastEdit.current ? lastEdit.current : {expected_revision:base.revision,values:{[entry.key]:value}};
    lastEdit.current = edit;setFailure(undefined);setSaved(false);
    try {
      const confirmed = await store.save(edit);
      const latest = confirmed.entries.find(value=>value.key===entry.key);
      if (latest) {setBase({entry:latest,revision:confirmed.revision});resetDraft(latest);setSaved(true);}
    } catch (error) {setFailure(configSaveFailure(error,entry.key));}
  };
  const edit = (value: string) => {
    if (!dirty) setBase({entry,revision:document.revision});
    setDraft(value);setFailure(undefined);setSaved(false);
  };
  const reloadField = async () => {
    await store.load();
    const latest = store.current();
    if (latest.error || !latest.document) return;
    const confirmed = latest.document.entries.find(value=>value.key===entry.key);
    if (confirmed) {setBase({entry:confirmed,revision:latest.document.revision});resetDraft(confirmed);setFailure(undefined);setSaved(false);}
  };
  const choices = unitChoices(entry.unit);
  const label = hasKey(`room.setting.${entry.key}.label`) ? t(`room.setting.${entry.key}.label`) : entry.label;
  const meaning = hasKey(`room.setting.${entry.key}.help`) ? t(`room.setting.${entry.key}.help`) : entry.meaning;
  const tip = settingTips[entry.key];
  const help = tip !== undefined ? (tip === null ? null : t(tip)) : <><p>{meaning}</p><p>{t("config.default", {value: entry.unit === "choice" ? t(`config.limitResume.${entry.default}`) : formatSettingValue(entry.default,entry.unit,entry.never_value)})}</p></>;
  // W-2: a unit suffix sits inside the field's own line, never wrapped under it.
  const unitSuffix = entry.unit === "percent" ? "%" : entry.unit === "per_second" ? t("config.perSecond") : undefined;
  const field = <Input className="ui-input" id={id} aria-label={label} type={numeric ? "number" : "text"} step={numeric ? 1 : undefined} disabled={never} readOnly={saving} value={currentDraft} onChange={event=>edit(event.target.value)}/>;
  return <FormRow className="config-entry" data-config-key={entry.key} label={label} htmlFor={entry.unit === "format" ? undefined : id} help={help}>
    {entry.unit === "format" ? <p className="config-value" tabIndex={-1}>{formatSettingValue(entry.saved,entry.unit)}</p> : <form className="config-entry-form" data-with-unit={choices.length > 0 ? "true" : undefined} noValidate onSubmit={event=>{event.preventDefault();void submit();}}>
      {entry.unit === "boolean"
        ? <Switch id={id} aria-label={label} label={null} checked={currentDraft==="true"} disabled={saving} onChange={event=>edit(String(event.target.checked))}/>
        : entry.unit === "choice"
          ? <Select id={id} aria-label={label} value={currentDraft} disabled={saving} onChange={event=>edit(event.target.value)}>
              {limitResumeChoices.map(value=><option key={value} value={value}>{t(`config.limitResume.${value}`)}</option>)}
            </Select>
        : unitSuffix
          ? <span className="config-field-unit">{field}<span>{unitSuffix}</span></span>
          : field}
      {choices.length > 0 && <Select aria-label={t("config.unitFor", {label})} value={choices.find(choice=>choice.factor===factor)?.label} disabled={never || saving} onChange={event=>{const next=changeUnit({number:draft,factor},choices.find(choice=>choice.label===event.target.value)!.factor);edit(next.number);setFactor(next.factor);}}>{choices.map(choice=><option key={choice.factor} value={choice.label}>{choice.label}</option>)}</Select>}
      {entry.never_value !== null && <Switch aria-label={t("config.never")} label={t("config.never")} checked={never} disabled={saving} onChange={event=>{if (!dirty) setBase({entry,revision:document.revision});setNever(event.target.checked);setFailure(undefined);setSaved(false);}}/>}
      {dirty && <Button variant="outline" type="submit" disabled={!!view.saving || view.reloading}>{saving?t("config.saving"):t("config.save")}</Button>}
      <span className="config-save-status" role="status">{saved ? t("config.saved") : ""}</span>
    </form>}
    {entry.applies_at_next_start && <p className="field-note">{t("config.appliesNextStart", {running: formatSettingValue(entry.running,entry.unit,entry.never_value)})}</p>}
    {changed && !saving && <Alert tone="warning" title={changedElsewhereText()} detail={<Button variant="outline" disabled={!!view.saving || view.reloading} onClick={()=>void reloadField()}>{t("config.reload")}</Button>}/>}
    {failure && <div role="alert" className="validation-error">{failure.messages.map((line,index)=><p key={index}>{say(line)}</p>)}
      {failure.action && <Button variant="outline" disabled={!!view.saving || view.reloading} onClick={()=>failure.action==="reload"?void store.reload():void submit(true)}>{failure.action==="reload"?t("config.reload"):t("config.retry")}</Button>}
    </div>}
  </FormRow>;
}
