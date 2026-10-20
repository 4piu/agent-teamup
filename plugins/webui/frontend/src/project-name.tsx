import {useEffect, useState} from "react";
import type {ProjectSettings, ProjectStore} from "./project";
import {Alert, Button, FormRow, FormSection, Input} from "./ui";

/**
 * The top bar's title: the project's alias, or "Teamup". It also names the
 * browser tab. Editing has one home in General (owner, 2026-10-14).
 */
export function ProjectName({store, projectID}: {store: ProjectStore | undefined; projectID?: string}) {
  const [settings, setSettings] = useState<ProjectSettings>(() => store?.current() ?? {revision: 0, alias: null});
  useEffect(() => {
    if (!store) return;
    const unsubscribe = store.subscribe(() => setSettings(store.current()));
    const reload = () => void store.load();
    reload();
    window.addEventListener("focus", reload);
    return () => { unsubscribe(); window.removeEventListener("focus", reload); };
  }, [store]);
  useEffect(() => { document.title = settings.alias ? `${settings.alias} · Teamup` : "Teamup"; }, [settings.alias]);
  return <div className="project-name">
    <h1 title={projectID ? `Project ${projectID}` : undefined}>{settings.alias ?? "Teamup"}</h1>
  </div>;
}

/**
 * The project name in a text box in Settings → General, edited in place; Save
 * and Cancel appear once it differs from the saved name. A save replaces only
 * the alias the edit started from, so a rename made elsewhere is flagged first.
 */
export function ProjectRenameAction({store}: {store: ProjectStore}) {
  const [settings, setSettings] = useState(() => store.current());
  useEffect(() => store.subscribe(() => setSettings(store.current())), [store]);
  // The alias this edit started from; a save replaces only that one.
  const [base, setBase] = useState(settings.alias);
  const [value, setValue] = useState(settings.alias ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const trimmed = value.trim();
  const dirty = trimmed !== (base ?? "");
  // With nothing typed, the box follows the saved name; an unsaved draft is never replaced.
  useEffect(() => { if (!dirty && settings.alias !== base) { setBase(settings.alias); setValue(settings.alias ?? ""); } }, [dirty, settings.alias, base]);
  const stale = dirty && settings.alias !== base;
  // The limit is 128 characters as people count them (code points), not
  // UTF-16 units, so the box does not cut a name short (Codex review).
  const length = [...trimmed].length;
  const tooLong = length > 128;
  const cancel = () => { setValue(base ?? ""); setError(undefined); };
  const save = async () => {
    if (!dirty || busy || stale || tooLong) return;
    setBusy(true); setError(undefined);
    try { await store.save(base, trimmed ? trimmed : null); const alias = store.current().alias; setBase(alias); setValue(alias ?? ""); }
    catch (cause) { setError(cause instanceof Error ? cause.message : "The project name was not saved."); }
    finally { setBusy(false); }
  };
  const loadError = store.loadError();
  return <FormSection title="Project"><FormRow label="Project name" help="Shown in this browser and its tab.">
    <form className="compact-form project-name-form" onSubmit={(event) => { event.preventDefault(); void save(); }}>
      <Input aria-label="Project name" disabled={busy} value={value} placeholder="Teamup" aria-invalid={tooLong || undefined} aria-describedby={tooLong ? "project-name-length" : undefined} onChange={(event) => setValue(event.target.value)} />
      {tooLong && <p id="project-name-length" className="validation-error">{length} characters; the limit is 128.</p>}
      {stale && <Alert tone="warning" title="Changed elsewhere" detail={`Current name: ${settings.alias ?? "none"}.`}
        secondaryAction={{label: "Use theirs", onClick: () => { setBase(settings.alias); setValue(settings.alias ?? ""); setError(undefined); }}}
        action={{label: "Keep mine", onClick: () => { setBase(settings.alias); setError(undefined); }}} />}
      {loadError && !error && <p className="validation-error" role="alert">{loadError}</p>}
      {error && !stale && <p className="validation-error" role="alert">{error}</p>}
      {dirty && <div className="dialog-actions"><Button variant="outline" className="secondary" type="button" disabled={busy} onClick={cancel}>Cancel</Button>
        <Button variant="default" className="primary" type="submit" disabled={busy || stale || tooLong}>Save</Button></div>}
    </form>
  </FormRow></FormSection>;
}
