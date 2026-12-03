import {useT} from "../i18n";
import {Alert, type AlertProps} from "./alert";

export type Notice = Omit<AlertProps, "tone"> & {key: string; tone: "warning" | "info"};

/** Notices with the same key are one notice; the last one given wins and keeps the first one's place. */
export function dedupeNotices(notices: Notice[]): Notice[] {
  const byKey = new Map<string, Notice>();
  for (const notice of notices) byKey.set(notice.key, notice);
  return [...byKey.values()];
}

/**
 * The one region at the top of the main content for info and warning notices (P13). It sits in the page flow, so it never
 * overlays the composer or the profile. Renders nothing when there is nothing to say.
 */
export function NoticeStack({notices}: {notices: Notice[]}) {
  const t = useT();
  const shown = dedupeNotices(notices);
  if (shown.length === 0) return null;
  return <section className="ui-notice-stack" aria-label={t("ui.notices")}>{shown.map(({key, ...alert}) => <Alert key={key} {...alert} />)}</section>;
}
