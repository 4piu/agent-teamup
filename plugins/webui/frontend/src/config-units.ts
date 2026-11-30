import type {ConfigEntry} from "./config-settings";

export type ConfigUnit = "duration_ms" | "bytes" | "count" | "percent" | "per_second" | "boolean" | "text" | "format";
export interface NumberDraft {number: string; factor: number}
const durations = [{label:"milliseconds",factor:1},{label:"seconds",factor:1000},{label:"minutes",factor:60000},{label:"hours",factor:3600000},{label:"days",factor:86400000}];
const bytes = [{label:"bytes",factor:1},{label:"KB",factor:1024},{label:"MB",factor:1048576},{label:"GB",factor:1073741824}];
export function unitChoices(unit: ConfigUnit) {return unit === "duration_ms" ? durations : unit === "bytes" ? bytes : [];}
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
  if (neverValue !== null && value === neverValue) return "Never";
  if (typeof value !== "number") return value === null || value === "" ? "none" : String(value);
  const draft = openingNumber(value,unit), choice = unitChoices(unit).find(choice=>choice.factor === draft.factor);
  if (choice) {
    const label = Number(draft.number) === 1 && (unit === "duration_ms" || choice.label === "bytes") ? choice.label.slice(0,-1) : choice.label;
    return `${draft.number} ${label}`;
  }
  return `${value}${unit === "percent" ? "%" : unit === "per_second" ? " per second" : ""}`;
}
export function boundsMessage(entry: Pick<ConfigEntry,"unit"|"minimum"|"maximum">): string {
  // Bounds for counts, percent and rates use plain numbers, as TD-12 specifies.
  const unit = entry.unit === "duration_ms" || entry.unit === "bytes" ? entry.unit : "count";
  const min = formatSettingValue(entry.minimum,unit), max = formatSettingValue(entry.maximum,unit);
  return entry.minimum !== null && entry.maximum !== null ? `Use ${min} to ${max}.` : entry.minimum !== null ? `Use at least ${min}.` : `Use at most ${max}.`;
}
