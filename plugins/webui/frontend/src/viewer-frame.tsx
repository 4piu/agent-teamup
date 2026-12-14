import type {ReactNode, RefObject} from "react";
import {createPortal} from "react-dom";
import {Icon} from "./icons";
import {useT} from "./i18n";
import {Dialog} from "./ui";

export function FileDownload({url, name, labelled = false}: {url: string; name: string; labelled?: boolean}) {
  const t = useT();
  const label = t("viewer.download", {name});
  return <a className={labelled ? "ui-button" : "icon-button"} data-variant={labelled ? "outline" : undefined}
    href={url} download={name} aria-label={label} data-tooltip={labelled ? undefined : label}>
    {labelled ? t("attach.menuDownload") : <Icon name="download"/>}
  </a>;
}

export function ViewerFrame({name, kind, close, returnTo, toolbar, children}: {
  name: string; kind: "image" | "file"; close: () => void; returnTo?: RefObject<HTMLElement | null>;
  toolbar: ReactNode; children: ReactNode;
}) {
  return createPortal(<Dialog open title={name} className={`${kind}-viewer`} actions="none" onClose={close} returnTo={returnTo}>
    <div className="image-viewer-toolbar">{toolbar}</div>
    {children}
  </Dialog>, document.body);
}
