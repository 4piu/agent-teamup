import {useMemo} from "react";
import {useT} from "./i18n";
import {authMessage} from "./browser-entry";
import {useSay, words} from "./words";

/** The screens drawn before the room page mounts show the bundled English at once and the language once its catalog has arrived (L-2); a failed catalog is told on the room page (L-3), not here. */
/** The waiting screen of a tab that is not admitted yet. */
export function TabLimitScreen() {
  const t = useT();
  return <div className="authenticated-frame"><div className="auth-overlay" role="status" aria-live="polite"><div><h1>{t("tabLimit.heading")}</h1><p>{t("tabLimit.message")}</p></div></div></div>;
}

/** The last-resort page when the page cannot start. */
export function FatalScreen({error}: {error: unknown}) {
  const t = useT(), say = useSay();
  const detail = useMemo(() => authMessage(error, words("browserEntry.connect")), [error]);
  return <main className="fatal"><h1>{t("main.fatal")}</h1><p>{say(detail)}</p></main>;
}
