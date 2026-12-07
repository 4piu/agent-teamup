import {readFileSync} from "node:fs";
import {expect, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {openSettings} from "./phone-controls";

export const languageSwitchLocales = ["en", "zh", "fr", "ru", "es"] as const;
export type LanguageSwitchLocale = typeof languageSwitchLocales[number];
export type Catalog = Record<string, string>;

const catalogURL = (locale: LanguageSwitchLocale) => new URL(`../frontend/src/locales/${locale}.json`, import.meta.url);
export function catalog(locale: LanguageSwitchLocale): Catalog {
  return JSON.parse(readFileSync(catalogURL(locale), "utf8")) as Catalog;
}

export const languageStorageKey = 'teamup.webui.v1:["prj_browser_test","/test-launch/","language"]';

export async function setStoredLanguage(page: Page, locale: LanguageSwitchLocale | "auto"): Promise<void> {
  await page.addInitScript(([key, value]) => localStorage.setItem(key, JSON.stringify(value)), [languageStorageKey, locale] as const);
}

export async function chooseLanguage(page: Page, locale: Exclude<LanguageSwitchLocale, "en"> | "en"): Promise<void> {
  await openSettings(page);
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await panel.getByRole("tab", {name: "General", exact: true}).click();
  const language = panel.getByRole("combobox", {name: "Language", exact: true});
  await expect(language).toBeVisible();
  await language.selectOption(locale);
  await expect(page.locator("html")).toHaveAttribute("lang", locale);
}

export async function chooseLanguageFromOtherTab(page: Page, locale: Exclude<LanguageSwitchLocale, "en">): Promise<void> {
  const control = await page.context().newPage();
  try {
    await openPaired(control);
    await expect(control.locator(".connection")).toHaveAttribute("data-state", "connected");
    await chooseLanguage(control, locale);
    await expect(page.locator("html")).toHaveAttribute("lang", locale);
    await page.evaluate(() => new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
  } finally {
    await control.close();
  }
}

const interpolation = /{{\s*([\w.]+)\s*}}/g;
const interpolate = (value: string, values: Record<string, string | number>) =>
  value.replace(interpolation, (_whole, name: string) => String(values[name] ?? `{{${name}}}`));

export function catalogText(locale: LanguageSwitchLocale, key: string, values: Record<string, string | number> = {}): string {
  const value = catalog(locale)[key];
  if (typeof value !== "string") throw new Error(`${locale} catalog has no ${key}`);
  return interpolate(value, values);
}

export function translated(locale: LanguageSwitchLocale, english: string): string {
  const source = catalog("en"), target = catalog(locale);
  const exact = Object.entries(source).find(([, value]) => value === english);
  if (!exact) throw new Error(`English catalog has no exact value ${JSON.stringify(english)}`);
  const value = target[exact[0]];
  if (typeof value !== "string") throw new Error(`${locale} catalog has no ${exact[0]}`);
  return value;
}

const pluralSuffix = /_(zero|one|two|few|many|other)$/;
export function pluralText(locale: LanguageSwitchLocale, count: number, englishNeedle: string): string {
  const source = catalog("en"), target = catalog(locale);
  const found = Object.entries(source).find(([key, value]) => pluralSuffix.test(key) && value.includes(englishNeedle));
  if (!found) throw new Error(`English catalog has no plural containing ${JSON.stringify(englishNeedle)}`);
  const root = found[0].replace(pluralSuffix, "");
  const category = new Intl.PluralRules(locale).select(count);
  const value = target[`${root}_${category}`];
  if (typeof value !== "string") throw new Error(`${locale} catalog has no ${root}_${category}`);
  return interpolate(value, {count});
}

export async function openInStoredLanguage(page: Page, locale: LanguageSwitchLocale): Promise<void> {
  await setStoredLanguage(page, locale);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.locator("html")).toHaveAttribute("lang", locale);
}
