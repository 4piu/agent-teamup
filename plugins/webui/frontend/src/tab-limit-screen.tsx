import {useT} from "./i18n";
import {LanguageNotice} from "./language-runtime";

/** The waiting screen of a tab that is not admitted yet; it follows a language switch (L-2, L-10), as the catalog may arrive after it shows. */
export function TabLimitScreen() {
  const t = useT();
  return <div className="authenticated-frame"><LanguageNotice/><div className="auth-overlay" role="status" aria-live="polite"><div><h1>{t("tabLimit.heading")}</h1><p>{t("tabLimit.message")}</p></div></div></div>;
}
