import i18next from "i18next";
import {initReactI18next, useTranslation} from "react-i18next";
import en from "./locales/en.json" with {type: "json"};

/** The page's languages (AT-460). English is bundled; the others are loaded when chosen. */
export const languages = ["en", "zh", "fr", "ru", "es"] as const;
export type Language = (typeof languages)[number];

const instance = i18next.createInstance();
void instance.use(initReactI18next).init({
  lng: "en",
  fallbackLng: "en",
  resources: {en: {translation: en}},
  // Keys are flat `<area>.<name>` strings: the dot is part of the key, not a path.
  keySeparator: false,
  nsSeparator: false,
  // React escapes what it renders; escaping here would show `&amp;` for a name.
  interpolation: {escapeValue: false},
  returnNull: false,
  initAsync: false
});

/** The translate function for code outside components (state, helpers). Components use `useT()` so they re-render when the language changes. */
export const t = instance.t.bind(instance);
export const i18n = instance;
export function useT() { return useTranslation(undefined, {i18n: instance}).t; }
/** Whether the catalog has a sentence for this key (in the active language or English). */
export const hasKey = (key: string): boolean => instance.exists(key);
