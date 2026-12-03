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

export function usageWindowName(window: RuntimeLimitWindow, suffix?: string): string {
  const name = window.kind === "five_hour" ? t("usageWindow.fiveHour")
    : window.kind === "weekly" ? t("usageWindow.weekly")
    : window.window_minutes === 43200 ? t("usageWindow.monthly")
    : t("usageWindow.minutes", {count: window.window_minutes});
  return suffix ? `${name} (${suffix})` : name;
}

export function capitalizeWindowName(name: string): string {
  return name.charAt(0).toUpperCase() + name.slice(1);
}
