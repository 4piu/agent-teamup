import {useEffect, useId, useRef, useState, useSyncExternalStore, type ReactNode} from "react";
import type {ConfigDocument, ConfigEntry} from "./config-settings";
import {changedElsewhere, configSaveFailure, formatConfigValue, type ConfigEdit, type ConfigFailure, type ConfigSettingsStore} from "./config-settings";
import {Alert, Button, FormRow, FormSection, Input, Switch} from "./ui";
import "./config-settings.css";

const draftValue = (entry: ConfigEntry): string => entry.saved === null ? "" : typeof entry.saved === "string" ? entry.saved : String(entry.saved);

export function ConfigReload({store}: {store: ConfigSettingsStore}) {
  const view = useSyncExternalStore(store.subscribe,store.current,store.current);
  return <div className="config-toolbar">
    {view.reloadText && <div className="config-reload-result" role="status" tabIndex={0}><p>{view.reloadText}</p>{view.reloadProblems?.map((line,index)=><p key={index}>{line}</p>)}</div>}
    <Button variant="outline" disabled={!!view.saving || view.reloading} onClick={()=>void store.reload()}>{view.reloading ? "Reloading…" : "Reload"}</Button>
  </div>;
}

export function ConfigSettings({store, roomInstructions, focusKey, focusRequest = 0}: {store: ConfigSettingsStore; roomInstructions?: ReactNode; focusKey?: string; focusRequest?: number}) {
  const view = useSyncExternalStore(store.subscribe,store.current,store.current);
  useEffect(()=>{void store.load();void store.loadPlugins();},[store]);
  const document = view.document;
  const root = useRef<HTMLDivElement>(null);
  useEffect(()=>{if (focusKey && document) root.current?.querySelector<HTMLElement>(`[data-config-key="${CSS.escape(focusKey)}"] input`)?.focus();},[focusKey,focusRequest,!!document]);
  return <div className="config-settings" ref={root}>
    {view.error && <Alert tone="error" title={view.error} action={{label:"Retry",onClick:()=>void store.load()}}/>}
    {[...(document?.problems??[]),...view.problems].map((line,index)=><p className="validation-error" role="alert" key={index}>{line}</p>)}
    {!document && !view.error && <p role="status">Loading…</p>}
    {document && <>
      <FormSection title="Room">{document.entries.map(entry=><ConfigEntryField key={entry.key} entry={entry} document={document} store={store}/>)}{roomInstructions}</FormSection>
      {view.pluginError && <Alert tone="error" title={view.pluginError} action={{label:"Retry",onClick:()=>void store.loadPlugins()}}/>}
      {!view.pluginsLoading && Object.entries(document.plugins??{}).map(([id,settings])=><FormSection key={id} title={view.plugins.find(plugin=>plugin.plugin_id===id)?.display_name??id}>
        <p className="field-note">Edit plugins/{id}.json, then Reload.</p>
        {Object.entries((settings??{}) as Record<string,unknown>).map(([key,value])=><FormRow key={key} label={key}><code className="config-value">{formatConfigValue(value)}</code></FormRow>)}
      </FormSection>)}
      <FormSection title="Worker templates"><p className="field-note">Edit templates.json to change these.</p>
        {Object.entries((document.templates??{}) as Record<string,unknown>).map(([name,value])=><FormRow key={name} label={name}><pre className="config-value">{JSON.stringify(value,null,2)}</pre></FormRow>)}
      </FormSection>
    </>}
  </div>;
}

export function ConfigEntryField({entry, document, store}: {entry: ConfigEntry; document: ConfigDocument; store: ConfigSettingsStore}) {
  const view = useSyncExternalStore(store.subscribe,store.current,store.current);
  const [base,setBase] = useState({entry,revision:document.revision});
  const [draft,setDraft] = useState(()=>draftValue(entry));
  const [failure,setFailure] = useState<ConfigFailure>();
  const [saved,setSaved] = useState(false);
  const lastEdit = useRef<ConfigEdit>(undefined);
  const dirty = draft !== draftValue(base.entry);
  const saving = view.saving === entry.key;
  const currentDraft = !dirty && !saving ? draftValue(entry) : draft;
  const changed = dirty && document.revision !== base.revision;
  const id = useId();
  const reloaded = useRef(view.reloadVersion);
  useEffect(()=>{
    if (reloaded.current === view.reloadVersion) return;
    reloaded.current = view.reloadVersion;
    setBase({entry,revision:document.revision});setFailure(undefined);
  },[view.reloadVersion,entry,document.revision]);
  useEffect(()=>{
    if (!dirty && !saving && document.revision !== base.revision) {setBase({entry,revision:document.revision});setDraft(draftValue(entry));}
  },[dirty,saving,entry,document.revision,base.revision]);
  useEffect(()=>{if (!saved) return;const timer = window.setTimeout(()=>setSaved(false),3000);return ()=>window.clearTimeout(timer);},[saved]);
  const submit = async (retry = false) => {
    if (view.saving || view.reloading) return;
    if (entry.key === "display_name" && draft !== "" && ([...draft].length > 128 || /[\p{Cc}]/u.test(draft))) {
      setFailure({messages:["Use 1–128 characters with no control characters, or leave it empty."],problems:[]});return;
    }
    let value: unknown = draft;
    if (typeof entry.default === "number") {
      value = Number(draft);
      if (!draft.trim() || !Number.isInteger(value)) {setFailure({messages:["Enter a whole number."],problems:[]});return;}
    } else if (typeof entry.default === "boolean") value = draft === "true";
    else value = draft === "" ? null : draft;
    const edit = retry && lastEdit.current ? lastEdit.current : {expected_revision:base.revision,values:{[entry.key]:value}};
    lastEdit.current = edit;setFailure(undefined);setSaved(false);
    try {
      const confirmed = await store.save(edit);
      const latest = confirmed.entries.find(value=>value.key===entry.key);
      if (latest) {setBase({entry:latest,revision:confirmed.revision});setDraft(draftValue(latest));setSaved(true);}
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
    if (confirmed) {setBase({entry:confirmed,revision:latest.document.revision});setDraft(draftValue(confirmed));setFailure(undefined);setSaved(false);}
  };
  return <div data-config-key={entry.key}><FormRow label={entry.key} htmlFor={id} help={entry.meaning}>
    <p className="config-confirmed"><code>{formatConfigValue(entry.saved)}</code></p>
    {entry.key !== "format_version" && <form className="config-entry-form" onSubmit={event=>{event.preventDefault();void submit();}}>
      {typeof entry.default === "boolean"
        ? <Switch id={id} aria-label={entry.key} label={null} checked={currentDraft==="true"} disabled={saving} onChange={event=>edit(String(event.target.checked))}/>
        : <Input className="ui-input" id={id} aria-label={entry.key} type={typeof entry.default === "number" ? "number" : "text"} step={typeof entry.default === "number" ? 1 : undefined} readOnly={saving} value={currentDraft} onChange={event=>edit(event.target.value)}/>}
      <Button variant="outline" type="submit" disabled={!dirty || !!view.saving || view.reloading}>{saving?"Saving…":"Save"}</Button>
      <span className="config-save-status" role="status">{saved ? "Saved" : ""}</span>
    </form>}
    <p className="field-note">Default: {formatConfigValue(entry.default)}</p>
    {entry.key === "display_name" && <p className="field-note">Leave it empty to show no name.</p>}
    {entry.applies_at_next_start && <p className="field-note">Applies at next start · running: {formatConfigValue(entry.running)}</p>}
    {changed && !saving && <Alert tone="warning" title={changedElsewhere} detail={<Button variant="outline" disabled={!!view.saving || view.reloading} onClick={()=>void reloadField()}>Reload</Button>}/>}
    {failure && <div role="alert" className="validation-error">{failure.messages.map((line,index)=><p key={index}>{line}</p>)}
      {failure.action && <Button variant="outline" disabled={!!view.saving || view.reloading} onClick={()=>failure.action==="reload"?void store.reload():void submit(true)}>{failure.action==="reload"?"Reload":"Retry"}</Button>}
    </div>}
  </FormRow></div>;
}
