import {t} from "./i18n";

/** Exact decimal aggregates stay exact until human-readable rounding. */
export function attachmentBytes(value: string | number): string {
  const source = String(value);
  if (!/^\d+$/.test(source)) return t("bytes.unknown");
  const bytes = BigInt(source);
  if (bytes < 1024n) return t("bytes.small", {value: String(bytes)});
  const units = ["KB", "MB", "GB", "TB", "PB", "EB"];
  let scale = 1024n, unit = 0;
  while (bytes >= scale * 1024n && unit < units.length - 1) { scale *= 1024n; unit++; }
  const tenths = (bytes * 10n + scale / 2n) / scale;
  return `${tenths / 10n}${tenths % 10n === 0n ? "" : `.${tenths % 10n}`} ${units[unit]}`;
}
