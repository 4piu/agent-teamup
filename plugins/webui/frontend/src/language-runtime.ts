import {useEffect, useSyncExternalStore} from "react";
import {usePreference} from "./browser-storage";
import {i18n, languages, type Language} from "./i18n";
import {chooseLanguage, type LanguageSetting} from "./language";

/** Each language's name in itself (the Language choices are never translated). */
export const languageNames: Record<Language, string> = {en: "English", zh: "中文", fr: "Français", ru: "Русский", es: "Español", ar: "العربية"};

type Catalog = Record<string, string>;
type Fetcher = (input: string, init?: RequestInit) => Promise<Response>;
const loaded = new Set<Language>(["en"]);
let shown: Language = "en";
let failed: Language | undefined;
let sequence = 0;
let requested: Language | undefined;
const listeners = new Set<() => void>();
const emit = () => listeners.forEach(fn => fn());

/** The language the page shows now (L-2). */
export const shownLanguage = (): Language => shown;
export const shownDirection = (): "ltr" | "rtl" => shown === "ar" ? "rtl" : "ltr";
/** The language whose catalog failed to load and is not shown (L-3), until it is dismissed or a later switch or load succeeds. */
export const failedLanguage = (): Language | undefined => failed;
/** The person has seen the failure notice on the room page: it is not shown again for this failure. */
export function dismissLanguageFailure(): void { if (failed) { failed = undefined; emit(); } }
export const subscribeLanguage = (fn: () => void) => { listeners.add(fn); return () => { listeners.delete(fn); }; };
export function usePageDirection(): "ltr" | "rtl" {
  return useSyncExternalStore(subscribeLanguage, shownDirection, shownDirection);
}
export function useFailedLanguage(): Language | undefined { return useSyncExternalStore(subscribeLanguage, failedLanguage, failedLanguage); }
/** L-3, always in English: the page stays in the language it had. */
export const languageFailureText = (language: Language): string => i18n.getFixedT("en")("language.loadFailed", {language: languageNames[language]});

function show(language: Language): void {
  shown = language;
  failed = undefined;
  const root = document.documentElement;
  root.lang = language;
  root.dir = shownDirection();
  void i18n.changeLanguage(language);
  emit();
}

/** The catalog's address next to `app.js`: the page's own address or its signed-in one. */
export const catalogURL = (language: Language): string => new URL(`locales/${language}.json`, document.baseURI).href;

async function fetchCatalog(language: Language, fetcher: Fetcher): Promise<Catalog> {
  const response = await fetcher(catalogURL(language), {credentials: "same-origin"});
  if (!response.ok) throw new Error(`catalog ${language}: ${response.status}`);
  const body: unknown = await response.json();
  if (!body || typeof body !== "object" || Array.isArray(body)) throw new Error(`catalog ${language}: not an object`);
  return body as Catalog;
}

/**
 * L-1 to L-4: shows the language the setting asks for. A language not yet loaded is fetched first and the page stays in the previous
 * language until it arrives; a failure keeps the previous language and is reported by `failedLanguage`, and the stored setting stays so
 * the next load tries again. A later call supersedes one still loading.
 */
export async function applyLanguage(setting: LanguageSetting, browserLanguages: readonly string[] = navigator.languages ?? [], fetcher: Fetcher = (input, init) => fetch(input, init)): Promise<void> {
  const target = chooseLanguage(setting, browserLanguages);
  // The same language asked for again (the page start, then the mounted app) is one load: its failure stays shown and the next page load tries again.
  if (target === requested) return;
  requested = target;
  const turn = ++sequence;
  if (loaded.has(target)) { if (target !== shown || failed) show(target); return; }
  try {
    const catalog = await fetchCatalog(target, fetcher);
    if (turn !== sequence) return;
    i18n.addResourceBundle(target, "translation", catalog, true, true);
    loaded.add(target);
    show(target);
  } catch (error) {
    if (turn !== sequence) return;
    console.warn("Teamup language catalog failed", target, error);
    failed = target;
    emit();
  }
}

/** For tests: back to a page that has only English. */
export function resetLanguageForTest(): void {
  for (const language of languages) if (language !== "en") { i18n.removeResourceBundle(language, "translation"); loaded.delete(language); }
  sequence++; requested = undefined; show("en");
}

/** The Language choice of this browser (Settings → General); a change, from this tab or another, applies at once (L-2). */
export function useLanguageSetting(): [LanguageSetting, (value: LanguageSetting) => void] {
  const [setting, set] = usePreference("language");
  useEffect(() => { void applyLanguage(setting); }, [setting]);
  return [setting, set];
}
