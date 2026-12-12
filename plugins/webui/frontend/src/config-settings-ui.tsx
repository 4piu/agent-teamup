import {useCallback, useEffect, useId, useRef, useState, useSyncExternalStore, type ReactNode} from "react";
import type {ConfigDocument, ConfigEntry} from "./config-settings";
import {changedElsewhereText, configSaveFailure, type ConfigEdit, type ConfigFailure, type ConfigSettingsStore} from "./config-settings";
import {IconButton} from "./icons";
import {hasKey, useT} from "./i18n";
import {useSay, words} from "./words";
import {Alert, Button, FormDisclosure, FormRow, FormSection, Input, Select, Switch} from "./ui";

import {boundsWords, changeUnit, configNumber, formatSettingValue, openingNumber, unitChoices} from "./config-units";

const limitResumeChoices = ["always", "mail", "never"] as const;

const draftValue = (entry: ConfigEntry): string => entry.saved === null ? "" : typeof entry.saved === "string" ? entry.saved : String(entry.saved);

export function ConfigReload({store}: {store: ConfigSettingsStore}) {
  const t = useT();
  const say = useSay();
  const view = useSyncExternalStore(store.subscribe,store.current,store.current);
  useEffect(()=>{
    // Settings reads the configuration when it opens, and again when the person comes back to the tab or window while it is open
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
  // a switch's current state on the page (its unsaved draft, else its saved value) decides whether the rows shown with it appear.
  const [switches, setSwitches] = useState<Record<string, boolean>>({});
  const reportSwitch = useCallback((key: string, on: boolean) => setSwitches(current => current[key] === on ? current : {...current, [key]: on}), []);
  const shown = (entry: ConfigEntry): boolean => {
    const key = entry.shown_with;
    if (!key) return true;
    return switches[key] ?? document?.entries.find(value => value.key === key)?.saved === true;
  };
  // the person's choice of "After a wait" while the saved value is Never; the wait row then opens with the default as an unsaved draft.
  const [lowWait, setLowWait] = useState(false);
  const lowSaved = document?.entries.find(entry => entry.key === "low_delay_ms")?.saved;
  useEffect(() => { if (lowSaved !== -1) setLowWait(false); }, [lowSaved]);
  const rows = (group: ConfigEntry["group"]) => document?.entries.filter(entry => entry.group === group && shown(entry)).flatMap(entry => entry.key === "low_delay_ms"
    ? [<LowPriorityChoice key="low_priority_choice" entry={entry} document={document} store={store} wait={lowSaved !== -1 || lowWait} onWait={() => setLowWait(true)} onOnly={() => setLowWait(false)} />,
      ...(lowSaved !== -1 || lowWait ? [<ConfigEntryField key={entry.key} entry={entry} document={document} store={store} onSwitch={reportSwitch} />] : [])]
    : [<ConfigEntryField key={entry.key} entry={entry} document={document} store={store} onSwitch={reportSwitch} />]);
  const advanced = rows("advanced");
  return <div className="config-settings" ref={root}>
    {view.error && <Alert tone="error" title={say(view.error)} action={{label: t("config.retry"), onClick: () => void store.load()}} />}
    {[...(document?.problems ?? []), ...(view.problemsPlugin ? [] : view.problems)].map((line, index) => <p className="validation-error" role="alert" key={index}>{line}</p>)}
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

export function ConfigEntryField({entry, document, store, onSwitch}: {entry: ConfigEntry; document: ConfigDocument; store: ConfigSettingsStore; onSwitch?: (key: string, on: boolean) => void}) {
  const t = useT();
  const say = useSay();
  const view = useSyncExternalStore(store.subscribe,store.current,store.current);
  const [base,setBase] = useState({entry,revision:document.revision});
  // a saved Never (-1) has no number of its own; the wait row opens with the entry's default.
  const initial = (entry: ConfigEntry) => typeof entry.saved === "number" ? openingNumber(entry.saved === entry.never_value && typeof entry.default === "number" ? entry.default : entry.saved,entry.unit) : {number:draftValue(entry),factor:1};
  const [draft,setDraft] = useState(()=>initial(entry).number);
  const [factor,setFactor] = useState(()=>initial(entry).factor);
  const resetDraft = (entry: ConfigEntry) => {const value=initial(entry);setDraft(value.number);setFactor(value.factor);};
  const numeric = typeof entry.default === "number";
  const draftWire = numeric ? configNumber({number:draft,factor},false,entry.never_value) : typeof entry.default === "boolean" ? draft === "true" : draft === "" ? (entry.default === null ? null : "") : draft;
  const [failure,setFailure] = useState<ConfigFailure>();
  const [saved,setSaved] = useState(false);
  const lastEdit = useRef<ConfigEdit>(undefined);
  const dirty = draftWire !== base.entry.saved;
  const saving = view.savingPlugin === undefined && view.saving === entry.key;
  const currentDraft = draft;
  const changed = dirty && document.revision !== base.revision;
  const id = useId();
  const isSwitch = entry.unit === "boolean";
  useEffect(()=>{if (isSwitch) onSwitch?.(entry.key,draft==="true");},[isSwitch,onSwitch,entry.key,draft]);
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
  // every entry's ⓘ is the room's text for it, then its default.
  const help = <><p>{meaning}</p><p>{t("config.default", {value: entry.unit === "choice" ? t(`config.limitResume.${entry.default}`) : formatSettingValue(entry.default,entry.unit,entry.never_value)})}</p></>;
  // a unit suffix sits inside the field's own line, never wrapped under it.
  const unitSuffix = entry.unit === "percent" ? "%" : entry.unit === "per_second" ? t("config.perSecond") : undefined;
  const field = <Input className="ui-input" id={id} aria-label={label} type={numeric ? "number" : "text"} step={numeric ? 1 : undefined} readOnly={saving} value={currentDraft} onChange={event=>edit(event.target.value)}/>;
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
      {choices.length > 0 && <Select aria-label={t("config.unitFor", {label})} value={choices.find(choice=>choice.factor===factor)?.label} disabled={saving} onChange={event=>{const next=changeUnit({number:draft,factor},choices.find(choice=>choice.label===event.target.value)!.factor);edit(next.number);setFactor(next.factor);}}>{choices.map(choice=><option key={choice.factor} value={choice.label}>{choice.label}</option>)}</Select>}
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

/**
 * low priority as a choice. "Only with other messages" is the stored value -1 and saves at once; "After a wait" shows the wait row,
 * and nothing is saved until that row's own Save. The wait row sits under this one (ConfigSettings) only while the wait is chosen.
 */
function LowPriorityChoice({entry, document, store, wait, onWait, onOnly}: {entry: ConfigEntry; document: ConfigDocument; store: ConfigSettingsStore; wait: boolean; onWait: () => void; onOnly: () => void}) {
  const t = useT();
  const say = useSay();
  const view = useSyncExternalStore(store.subscribe, store.current, store.current);
  const id = useId();
  const [pendingOnly, setPendingOnly] = useState(false);
  const [failure, setFailure] = useState<ConfigFailure>();
  const [saved, setSaved] = useState(false);
  useEffect(() => { if (!saved) return; const timer = window.setTimeout(() => setSaved(false), 3000); return () => window.clearTimeout(timer); }, [saved]);
  const saving = view.saving === entry.key && pendingOnly;
  const only = async () => {
    setFailure(undefined); setSaved(false);
    if (entry.saved === entry.never_value) { onOnly(); return; }
    setPendingOnly(true);
    try {
      await store.save({expected_revision: document.revision, values: {[entry.key]: entry.never_value}});
      onOnly(); setSaved(true);
    } catch (error) { setFailure(configSaveFailure(error, entry.key)); }
    finally { setPendingOnly(false); }
  };
  const value = pendingOnly || !wait ? "only" : "wait";
  return <FormRow className="config-entry" data-config-key="low_priority" label={t("config.lowPriority.label")} htmlFor={id} help={<p>{t("config.lowPriority.help")}</p>}>
    <div className="config-entry-form">
      <Select id={id} aria-label={t("config.lowPriority.label")} value={value} disabled={!!view.saving || view.reloading} onChange={event => { if (event.target.value === "only") void only(); else { setFailure(undefined); onWait(); } }}>
        <option value="wait">{t("config.lowPriority.wait")}</option>
        <option value="only">{t("config.lowPriority.only")}</option>
      </Select>
      <span className="config-save-status" role="status">{saving ? t("config.saving") : saved ? t("config.saved") : ""}</span>
    </div>
    {failure && <div role="alert" className="validation-error">{failure.messages.map((line, index) => <p key={index}>{say(line)}</p>)}
      {failure.action && <Button variant="outline" disabled={!!view.saving || view.reloading} onClick={() => failure.action === "reload" ? void store.reload() : void only()}>{failure.action === "reload" ? t("config.reload") : t("config.retry")}</Button>}
    </div>}
  </FormRow>;
}
