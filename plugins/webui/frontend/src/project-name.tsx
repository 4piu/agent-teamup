import {useEffect, useState} from "react";
import type {ProjectSettings, ProjectStore} from "./project";
import {Button, FormRow, FormSection} from "./ui";

/** R-8: header and tab title follow the room's running display name. */
export function ProjectName({store, projectID}: {store: ProjectStore | undefined; projectID?: string}) {
  const [settings, setSettings] = useState<ProjectSettings>(() => store?.current() ?? {displayName: null});
  useEffect(() => {
    if (!store) return;
    const unsubscribe = store.subscribe(() => setSettings(store.current()));
    const reload = () => void store.load();
    reload(); window.addEventListener("focus", reload);
    return () => { unsubscribe(); window.removeEventListener("focus", reload); };
  }, [store]);
  useEffect(() => { document.title = settings.displayName ? `${settings.displayName} · Teamup` : "Teamup"; }, [settings.displayName]);
  return <div className="project-name">{settings.displayName !== null && <h1 title={projectID ? `Project ${projectID}` : undefined}>{settings.displayName}</h1>}</div>;
}

/** R-8: editing returns with W-1; this slice presents the existing value. */
export function ProjectNameSettings({store, onChange}: {store: ProjectStore; onChange?: () => void}) {
  const [, redraw] = useState(0);
  const [retrying, setRetrying] = useState(false);
  useEffect(() => store.subscribe(() => redraw(value => value + 1)), [store]);
  const retry = async () => {
    if (retrying) return;
    setRetrying(true);
    try { await store.load(); } finally { setRetrying(false); }
  };
  const projectName = store.current().displayName;
  return <FormSection title="Project"><FormRow label="Project name">
    {store.loadError() ? <div role="alert">
      <p className="validation-error">{store.loadError()}</p>
      <Button type="button" variant="outline" disabled={retrying} aria-busy={retrying || undefined} onClick={() => void retry()}>Retry</Button>
    </div> : <>
      <p className="project-name-value" data-unset={projectName === null || undefined}>{projectName ?? "None"}</p>
      {onChange && <Button type="button" variant="outline" className="project-name-change" size="sm" onClick={onChange}>Change</Button>}
      <p className="field-note">Change it with: teamup config set display_name {"<name>"}</p>
    </>}
  </FormRow></FormSection>;
}
