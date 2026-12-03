import {useMemo, type ReactNode} from "react";
import {useT} from "./i18n";
import {LanguageNotice} from "./language-runtime";
import {authMessage} from "./browser-entry";
import {useSay, words} from "./words";

/**
 * Every screen the page can show before the app mounts (the tab waiting screen, the pairing form, the fatal page) is drawn inside this frame, so each
 * shows the catalog-failure notice (L-3) and, being drawn with `useT()`, shows English at once and the language once its catalog has arrived (L-2).
 */
export function PreMountFrame({children}: {children: ReactNode}) {
  return <><LanguageNotice/>{children}</>;
}

/** The waiting screen of a tab that is not admitted yet. */
export function TabLimitScreen() {
  const t = useT();
  return <PreMountFrame><div className="authenticated-frame"><div className="auth-overlay" role="status" aria-live="polite"><div><h1>{t("tabLimit.heading")}</h1><p>{t("tabLimit.message")}</p></div></div></div></PreMountFrame>;
}

/** The last-resort page when the page cannot start. */
export function FatalScreen({error}: {error: unknown}) {
  const t = useT(), say = useSay();
  const detail = useMemo(() => authMessage(error, words("browserEntry.connect")), [error]);
  return <PreMountFrame><main className="fatal"><h1>{t("main.fatal")}</h1><p>{say(detail)}</p></main></PreMountFrame>;
}
