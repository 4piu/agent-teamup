import {attachmentBytes} from "./bytes";
import {t} from "./i18n";

/** A measured share of the machine: one decimal below 10, whole above, and `<0.1%` for a value that rounds to nothing. */
export function cpuText(percent: number): string {
  if (percent > 0 && percent < 0.1) return t("resources.cpuTiny");
  const value = percent < 10 ? (Math.round(percent * 10) / 10).toFixed(1) : String(Math.round(percent));
  return t("resources.cpu", {value});
}

/** The one line a member card shows for a measured worker. */
export function workerResourcesText(cpu: number, memory: number): string {
  return t("resources.workerValue", {cpu: cpuText(cpu), size: attachmentBytes(memory)});
}
