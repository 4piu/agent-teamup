import {useEffect, useId, useRef, useState, useSyncExternalStore, type ReactNode} from "react";
import type {ConfigDocument, ConfigEntry} from "./config-settings";
import {changedElsewhere, configSaveFailure, type ConfigEdit, type ConfigFailure, type ConfigSettingsStore} from "./config-settings";
import {IconButton} from "./icons";
import {Alert, Button, FormDisclosure, FormRow, FormSection, Input, Select, Switch} from "./ui";

import {boundsMessage, changeUnit, configNumber, formatSettingValue, openingNumber, unitChoices} from "./config-units";

// Page wording is keyed by the setting's wire name. The same document serves other clients.
const settingCopy: Partial<Record<string, [label: string, help?: string]>> = {
  display_name: ["Room name", "Shown at the top. Leave empty for none."],
  on_demand: ["Auto start/stop", "Stops when idle; starts when needed."],
  idle_timeout_ms: ["Idle timeout"],
  allow_dismissed_rejoin: ["Allow rejoin", "Removed agents may join again."],
  max_message_bytes: ["Max message size"],
  land_message_count: ["Messages per delivery", "0 shows only a count."],
  excerpt_bytes: ["Excerpt length", "Used in history and notices."],
  max_tool_result_bytes: ["Max tool result"],
  normal_delay_ms: ["Normal delay", "Wait before a normal message wakes an agent."],
  low_delay_ms: ["Low delay", "Never: it waits for other mail."],
  fetch_interval_ms: ["Mail check interval"],
  max_attachment_bytes: ["Max file size"],
  max_message_attachments: ["Files per message"],
  attachments_warn_bytes: ["Attachment warning", "Shown in diagnostics. Nothing is deleted."],
  usage_warn_percent: ["Usage warning", "Warns when an app's limit is nearly used."],
  log_max_bytes: ["Log file size"],
  log_keep: ["Logs kept"],
  backup_keep: ["Backups kept", "Older ones are removed."],
  connection_timeout_ms: ["Connection timeout"],
  dormant_probe_interval_ms: ["Room check interval"],
  event_batch_window_ms: ["Event batch window"],
  event_retention_ms: ["Change log retention", "Pages away longer reload fully."],
  max_replay_events: ["Replay limit", "Beyond this, pages reload fully."],
  idempotency_ttl_ms: ["Retry window"],
  service_change_rate_per_s: ["Plugin change rate"],
  service_change_burst: ["Plugin change burst"],
  format_version: ["File format"],
};

const draftValue = (entry: ConfigEntry): string => entry.saved === null ? "" : typeof entry.saved === "string" ? entry.saved : String(entry.saved);

export function ConfigReload({store}: {store: ConfigSettingsStore}) {
  const view = useSyncExternalStore(store.subscribe,store.current,store.current);
  useEffect(()=>{
    void store.load();
    // Files are edited outside the page: read again when the person comes back.
    const back = () => {if (document.visibilityState === "visible") void store.load();};
    window.addEventListener("focus",back);document.addEventListener("visibilitychange",back);
    return ()=>{window.removeEventListener("focus",back);document.removeEventListener("visibilitychange",back);};
  },[store]);
  return <div className="config-toolbar">
    {view.error && <Alert className="config-read-error" tone="error" title={view.error} action={{label:"Retry",onClick:()=>void store.load()}}/>}
    {view.reloadText && <div className="config-reload-result" role="status" tabIndex={0}><p>{view.reloadText}</p>{view.reloadProblems?.map((line,index)=><p key={index}>{line}</p>)}</div>}
    <IconButton icon={view.reloading ? "spinner" : "refresh"} label="Reload settings" disabled={!!view.saving || view.reloading || view.document?.files_edited !== true} onClick={()=>void store.reload()} />
  </div>;
}

export function ConfigSettings({store, roomInstructions, restartControl}: {
  store: ConfigSettingsStore; roomInstructions?: ReactNode; restartControl?: ReactNode;
}) {
  const view = useSyncExternalStore(store.subscribe, store.current, store.current);
  useEffect(() => { void store.load(); }, [store]);
  const document = view.document;
  const root = useRef<HTMLDivElement>(null);
  const advancedID = useId();
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const rows = (group: ConfigEntry["group"]) => document?.entries.filter(entry => entry.group === group)
    .map(entry => <ConfigEntryField key={entry.key} entry={entry} document={document} store={store} />);
  const advanced = rows("advanced");
  return <div className="config-settings" ref={root}>
    {view.error && <Alert tone="error" title={view.error} action={{label: "Retry", onClick: () => void store.load()}} />}
    {[...(document?.problems ?? []), ...view.problems].map((line, index) => <p className="validation-error" role="alert" key={index}>{line}</p>)}
    {!document && !view.error && <p role="status">Loading…</p>}
    {(document || restartControl) && <FormSection>{rows("room")}{restartControl}{document && roomInstructions}</FormSection>}
    {document && <>
      <FormSection title="Messages and delivery">{rows("messages")}{rows("delivery")}</FormSection>
      <FormSection title="Attachments and usage">{rows("attachments")}{rows("usage")}</FormSection>
      <FormSection title="Logs and backups">{rows("logs_and_backups")}</FormSection>
      <FormSection>
        <FormDisclosure label="Advanced" expanded={advancedOpen} controls={advancedID} onToggle={() => setAdvancedOpen(open => !open)}
          help="Change only if asked." />
        <div id={advancedID} className="ui-form-subrows" hidden={!advancedOpen}>{advanced}</div>
      </FormSection>
    </>}
  </div>;
}

export function ConfigEntryField({entry, document, store}: {entry: ConfigEntry; document: ConfigDocument; store: ConfigSettingsStore}) {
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
      setFailure({messages:["Use 1–128 characters with no control characters, or leave it empty."],problems:[]});return;
    }
    const value = draftWire;
    if (numeric && value === undefined) {setFailure({messages:["Enter a whole number."],problems:[]});return;}
    if (typeof value === "number" && value !== entry.never_value && ((entry.minimum !== null && value < entry.minimum) || (entry.maximum !== null && value > entry.maximum))) {
      setFailure({messages:[boundsMessage(entry)],problems:[]});return;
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
  const copy = settingCopy[entry.key];
  const label = copy?.[0] ?? entry.label;
  const help = copy ? copy[1] : <><p>{entry.meaning}</p><p>Default: {formatSettingValue(entry.default,entry.unit,entry.never_value)}</p></>;
  return <FormRow className="config-entry" data-config-key={entry.key} label={label} htmlFor={entry.unit === "format" ? undefined : id} help={help}>
    {entry.unit === "format" ? <p className="config-value" tabIndex={-1}>{formatSettingValue(entry.saved,entry.unit)}</p> : <form className="config-entry-form" noValidate onSubmit={event=>{event.preventDefault();void submit();}}>
      {entry.unit === "boolean"
        ? <Switch id={id} aria-label={label} label={null} checked={currentDraft==="true"} disabled={saving} onChange={event=>edit(String(event.target.checked))}/>
        : <Input className="ui-input" id={id} aria-label={label} type={numeric ? "number" : "text"} step={numeric ? 1 : undefined} disabled={never} readOnly={saving} value={currentDraft} onChange={event=>edit(event.target.value)}/>}
      {choices.length > 0 && <Select aria-label={`Unit for ${label}`} value={choices.find(choice=>choice.factor===factor)?.label} disabled={never || saving} onChange={event=>{const next=changeUnit({number:draft,factor},choices.find(choice=>choice.label===event.target.value)!.factor);edit(next.number);setFactor(next.factor);}}>{choices.map(choice=><option key={choice.factor} value={choice.label}>{choice.label}</option>)}</Select>}
      {entry.unit === "percent" && <span>%</span>}{entry.unit === "per_second" && <span>per second</span>}
      {entry.never_value !== null && <Switch aria-label="Never" label="Never" checked={never} disabled={saving} onChange={event=>{if (!dirty) setBase({entry,revision:document.revision});setNever(event.target.checked);setFailure(undefined);setSaved(false);}}/>}
      {dirty && <Button variant="outline" type="submit" disabled={!!view.saving || view.reloading}>{saving?"Saving…":"Save"}</Button>}
      <span className="config-save-status" role="status">{saved ? "Saved" : ""}</span>
    </form>}
    {entry.applies_at_next_start && <p className="field-note">Applies at next start · running: {formatSettingValue(entry.running,entry.unit,entry.never_value)}</p>}
    {changed && !saving && <Alert tone="warning" title={changedElsewhere} detail={<Button variant="outline" disabled={!!view.saving || view.reloading} onClick={()=>void reloadField()}>Reload</Button>}/>}
    {failure && <div role="alert" className="validation-error">{failure.messages.map((line,index)=><p key={index}>{line}</p>)}
      {failure.action && <Button variant="outline" disabled={!!view.saving || view.reloading} onClick={()=>failure.action==="reload"?void store.reload():void submit(true)}>{failure.action==="reload"?"Reload":"Retry"}</Button>}
    </div>}
  </FormRow>;
}
