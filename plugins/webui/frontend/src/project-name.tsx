import {useEffect, useRef, useState} from "react";
import {ActionDialog} from "./dialog";
import {IconButton} from "./icons";
import type {ProjectSettings, ProjectStore} from "./project";

/**
 * The top bar's title: the project's alias, or "Teamup" (owner, 2026-10-13:
 * "hover on the Teamup banner to display an edit button"). The alias also
 * names the browser tab; the project ID stays in the tooltip.
 */
export function ProjectName({store, projectID}: {store: ProjectStore | undefined; projectID?: string}) {
  const [settings, setSettings] = useState<ProjectSettings>(() => store?.current() ?? {revision: 0, alias: null});
  const [editing, setEditing] = useState(false);
  const [loadError, setLoadError] = useState<string>();
  const opener = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (!store) return;
    const unsubscribe = store.subscribe(() => { setSettings(store.current()); setLoadError(store.loadError()); });
    const reload = () => void store.load();
    reload();
    window.addEventListener("focus", reload);
    return () => { unsubscribe(); window.removeEventListener("focus", reload); };
  }, [store]);
  useEffect(() => { document.title = settings.alias ? `${settings.alias} · Teamup` : "Teamup"; }, [settings.alias]);
  return <div className="project-name">
    <h1 title={projectID ? `Project ${projectID}` : undefined}>{settings.alias ?? "Teamup"}</h1>
    {store && <IconButton buttonRef={opener} className="project-edit" icon="edit" label="Rename project" aria-haspopup="dialog" onClick={() => setEditing(true)} />}
    {editing && store && <RenameProject store={store} settings={settings} loadError={loadError} onDone={() => setEditing(false)} returnTo={opener} />}
  </div>;
}

export function ProjectRenameAction({store}: {store: ProjectStore}) {
  const [open, setOpen] = useState(false); const trigger = useRef<HTMLButtonElement>(null);
  const [settings, setSettings] = useState(() => store.current());
  useEffect(() => store.subscribe(() => setSettings(store.current())), [store]);
  return <><IconButton icon="edit" label="Rename project" buttonRef={trigger} onClick={() => setOpen(true)} />
    {open && <RenameProject store={store} settings={settings} loadError={store.loadError()} onDone={() => setOpen(false)} returnTo={trigger} />}</>;
}

function RenameProject({store, settings, loadError, onDone, returnTo}: {store: ProjectStore; settings: ProjectSettings; loadError?: string; onDone: () => void; returnTo: React.RefObject<HTMLButtonElement | null>}) {
  // The alias this edit started from; a save replaces only that one.
  const [base, setBase] = useState(settings.alias);
  const [value, setValue] = useState(settings.alias ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const stale = settings.alias !== base;
  // The limit is 128 characters as people count them (code points), not
  // UTF-16 units, so the box does not cut a name short (Codex review).
  const length = [...value.trim()].length;
  const tooLong = length > 128;
  const save = async (alias: string | null) => {
    setBusy(true); setError(undefined);
    try { await store.save(base, alias); onDone(); }
    catch (cause) { setError(cause instanceof Error ? cause.message : "The project name was not saved."); }
    finally { setBusy(false); }
  };
  return <ActionDialog title="Rename project" onClose={onDone} returnTo={returnTo} bare>
    <form className="compact-form" onSubmit={(event) => { event.preventDefault(); const trimmed = value.trim(); void save(trimmed ? trimmed : null); }}>
      <label>Project name<input autoFocus disabled={busy} value={value} placeholder="Teamup" aria-invalid={tooLong || undefined} aria-describedby={tooLong ? "project-name-length" : undefined} onChange={(event) => setValue(event.target.value)} /></label>
      {tooLong && <p id="project-name-length" className="validation-error">{length} characters; the limit is 128.</p>}
      <p className="field-note">Shown in the top bar and the browser tab for everyone using this project's Web UI. Leave it empty to show "Teamup".</p>
      {stale && <div className="notice warning"><p>Someone renamed the project while you were editing. Current name: {settings.alias ?? "none"}. Your draft is kept.</p>
        <button type="button" onClick={() => { setBase(settings.alias); setError(undefined); }}>Keep my name over the current one</button></div>}
      {loadError && !error && <p className="validation-error" role="alert">{loadError}</p>}
      {error && <p className="validation-error" role="alert">{error}</p>}
      <div className="dialog-actions"><button type="button" onClick={onDone}>Cancel</button>
        <button className="primary" type="submit" disabled={busy || stale || tooLong || value.trim() === (base ?? "")}>Save</button></div>
    </form>
  </ActionDialog>;
}
