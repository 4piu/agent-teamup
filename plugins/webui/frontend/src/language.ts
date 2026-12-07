import {languages, type Language} from "./i18n";

/** The language setting: a language, or `auto` to follow the browser. */
export type LanguageSetting = "auto" | Language;
export const languageSettings: readonly LanguageSetting[] = ["auto", ...languages];

/** `auto` takes the first of the browser's languages whose primary subtag is one of ours; any `zh` is Simplified Chinese; otherwise English. */
export function chooseLanguage(setting: LanguageSetting, browserLanguages: readonly string[]): Language {
  if (setting !== "auto") return setting;
  for (const tag of browserLanguages) {
    const primary = tag.toLowerCase().split(/[-_]/)[0] as Language;
    if ((languages as readonly string[]).includes(primary)) return primary;
  }
  return "en";
}
