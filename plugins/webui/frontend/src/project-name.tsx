import {useEffect, useState} from "react";
import type {ProjectSettings, ProjectStore} from "./project";
import {useT} from "./i18n";

/** R-8: header and tab title follow the room's running display name. */
export function ProjectName({store, projectID}: {store: ProjectStore | undefined; projectID?: string}) {
  const t = useT();
  const [settings, setSettings] = useState<ProjectSettings>(() => store?.current() ?? {displayName: null});
  useEffect(() => {
    if (!store) return;
    const unsubscribe = store.subscribe(() => setSettings(store.current()));
    const reload = () => void store.load();
    reload(); window.addEventListener("focus", reload);
    return () => { unsubscribe(); window.removeEventListener("focus", reload); };
  }, [store]);
  useEffect(() => { document.title = settings.displayName ? `${settings.displayName} · Teamup` : "Teamup"; }, [settings.displayName]);
  return <div className="project-name">{settings.displayName !== null && <h1 title={projectID ? t("project.id", {id: projectID}) : undefined}>{settings.displayName}</h1>}</div>;
}
