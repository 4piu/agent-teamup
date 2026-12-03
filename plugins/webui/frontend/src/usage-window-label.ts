import type {RuntimeLimitWindow} from "./types";
import {t} from "./i18n";

const modelGroupPrefix = "antigravity.";

/** UW-6: Antigravity names its buckets after model groups. */
export function usageModelGroup(window: RuntimeLimitWindow): string | undefined {
  if (!window.bucket_id.startsWith(modelGroupPrefix)) return undefined;
  const id = window.bucket_id.slice(modelGroupPrefix.length);
  if (!id) return undefined;
  return window.bucket_label?.trim().replace(/(?:^|\s+)models$/i, "").replaceAll(" and ", "/").trim() || id;
}

/** The window's name: lower case inside a sentence, `capital` at the start of a label (each its own catalog text). */
export function usageWindowName(window: RuntimeLimitWindow, suffix?: string, capital = false): string {
  const form = capital ? "usageWindowCapital" : "usageWindow";
  const name = window.kind === "five_hour" ? t(`${form}.fiveHour`)
    : window.kind === "weekly" ? t(`${form}.weekly`)
    : window.window_minutes === 43200 ? t(`${form}.monthly`)
    : t(`${form}.minutes`, {count: window.window_minutes});
  return suffix ? t("usageWindow.withSuffix", {name, suffix}) : name;
}
