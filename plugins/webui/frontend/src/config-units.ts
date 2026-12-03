import type {ConfigEntry} from "./config-settings";
import {say, words, type Words} from "./words";
import {t} from "./i18n";

export type ConfigUnit = "duration_ms" | "bytes" | "count" | "percent" | "per_second" | "boolean" | "text" | "format" | "choice";
export interface NumberDraft {number: string; factor: number}
export interface UnitChoice {name: string; label: string; factor: number}
// The words are keyed (singular and plural) and looked up when asked, so a language change applies.
const unitWord = (name: string, count: number) => t(`configUnits.${name}`, {count});
const choice = (name: string, factor: number): UnitChoice => ({name, label: unitWord(name, 2), factor});
export function unitChoices(unit: ConfigUnit): UnitChoice[] {
  return unit === "duration_ms" ? [choice("milliseconds", 1), choice("seconds", 1000), choice("minutes", 60000), choice("hours", 3600000), choice("days", 86400000)]
    : unit === "bytes" ? [choice("bytes", 1), {name: "kb", label: "KB", factor: 1024}, {name: "mb", label: "MB", factor: 1048576}, {name: "gb", label: "GB", factor: 1073741824}] : [];
}
export function openingNumber(value: number, unit: ConfigUnit): NumberDraft {
  const factor = value === 0 ? 1 : [...unitChoices(unit)].reverse().find(choice=>Number.isInteger(value/choice.factor))?.factor ?? 1;
  return {number:String(value/factor),factor};
}
export function changeUnit(draft: NumberDraft, factor: number): NumberDraft {
  const converted = Number(draft.number)*draft.factor/factor;
  return {number:draft.number.trim() && Number.isSafeInteger(converted) ? String(converted) : draft.number,factor};
}
export function configNumber(draft: NumberDraft, never: boolean, neverValue: number | null): number | undefined {
  if (never && neverValue !== null) return neverValue;
  const number = Number(draft.number), value = number*draft.factor;
  return draft.number.trim() && Number.isSafeInteger(number) && Number.isSafeInteger(value) ? value : undefined;
}
export function formatSettingValue(value: unknown, unit: ConfigUnit, neverValue: number | null = null): string {
  if (neverValue !== null && value === neverValue) return t("configUnits.never");
  if (typeof value !== "number") return value === null || value === "" ? t("configUnits.none") : String(value);
  const draft = openingNumber(value,unit), choice = unitChoices(unit).find(choice=>choice.factor === draft.factor);
  if (choice) {
    const label = Number(draft.number) === 1 && (unit === "duration_ms" || choice.name === "bytes") ? unitWord(choice.name, 1) : choice.label;
    return `${draft.number} ${label}`;
  }
  return `${value}${unit === "percent" ? "%" : unit === "per_second" ? ` ${t("configUnits.perSecond")}` : ""}`;
}
/** The bounds sentence kept as words: the numbers and units are read when it is shown, so it follows a language switch (L-10). */
export function boundsWords(entry: Pick<ConfigEntry,"unit"|"minimum"|"maximum">): Words {
  // Bounds for counts, percent and rates use plain numbers, as TD-12 specifies.
  const unit = entry.unit === "duration_ms" || entry.unit === "bytes" ? entry.unit : "count";
  const min = () => formatSettingValue(entry.minimum,unit), max = () => formatSettingValue(entry.maximum,unit);
  return entry.minimum !== null && entry.maximum !== null ? words("configUnits.useRange", {min, max}) : entry.minimum !== null ? words("configUnits.useAtLeast", {min}) : words("configUnits.useAtMost", {max});
}
export const boundsMessage = (entry: Pick<ConfigEntry,"unit"|"minimum"|"maximum">): string => say(boundsWords(entry));
