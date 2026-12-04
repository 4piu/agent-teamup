import {t} from "./i18n";
import type {Member, RuntimeLimitWindow} from "./types";
import {isManaged} from "./member-row-state";
import {formatTime} from "./time-format";
import {usageModelGroup, usageWindowName} from "./usage-window-label";

/** The warning percentage used while the room's setting can't be read (USAGEWARN U-10). */
export const defaultUsageWarnPercent = 80;
export const usageFreshMilliseconds = 15 * 60_000;
/** The page re-judges freshness this often (U-8). */
export const usageRefreshMilliseconds = 60_000;

export interface UsageLine {
  /** `bucket_id` and `slot`: one window across every source (U-7). */
  key: string;
  text: string;
  app: string;
  /** The window's name in a sentence, and the same at the start of a label. */
  window: string;
  windowCapital: string;
  observedAt: string;
  /** The reset time when the reading is fresh and has one; the line's `title` and the notice body use it. */
  resetsAt: string | null;
  percent: number;
  fresh: boolean;
  warn: boolean;
  /** The warning notice's title and body (U-9). */
  noticeTitle: string;
  noticeDetail?: string;
}

const appNames: Record<string, string> = {claude: "Claude", codex: "Codex", opencode: "OpenCode", copilot: "Copilot"};
const kindOrder: Record<RuntimeLimitWindow["kind"], number> = {five_hour: 0, weekly: 1, other: 2};

const appName = (window: RuntimeLimitWindow): string => window.bucket_label || appNames[window.bucket_id] || window.bucket_id;

/** U-8: a reading is fresh when it is current, recent and its window hasn't reset. */
export function isFreshReading(window: RuntimeLimitWindow, now: number): boolean {
  if (window.historical) return false;
  const observed = Date.parse(window.observed_at);
  if (!Number.isFinite(observed) || now - observed > usageFreshMilliseconds) return false;
  if (window.resets_at === null) return true;
  const resets = Date.parse(window.resets_at);
  return Number.isFinite(resets) && resets > now;
}

/** The setting from the configuration document's entries; 80 when it can't be read (U-10). */
export function usageWarnPercent(entries: ReadonlyArray<{key: string; running: unknown}> | undefined): number {
  const value = entries?.find((entry) => entry.key === "usage_warn_percent")?.running;
  return typeof value === "number" && Number.isFinite(value) && value >= 1 && value <= 100 ? value : defaultUsageWarnPercent;
}

/** B-11: the room's usage warning switch from the configuration document's entries; on while it can't be read. */
export function usageWarningOn(entries: ReadonlyArray<{key: string; running: unknown}> | undefined): boolean {
  return entries?.find((entry) => entry.key === "usage_warning")?.running !== false;
}

/** U-7: one line per (`bucket_id`, `slot`) across every member, in the layout sheet's order. */
export function usageLines(members: ReadonlyArray<Member>, now: number, warnPercent: number): UsageLine[] {
  const groups = new Map<string, RuntimeLimitWindow[]>();
  for (const member of members) {
    const windows = isManaged(member) ? member.worker?.limits ?? [] : member.runtime?.limits ?? [];
    for (const window of windows) {
      const key = `${window.bucket_id}\u0000${window.slot}`;
      const group = groups.get(key);
      if (group) group.push(window); else groups.set(key, [window]);
    }
  }
  const latest = (windows: RuntimeLimitWindow[]) => windows.reduce((best, window) => Date.parse(window.observed_at) > Date.parse(best.observed_at) ? window : best);
  const lines: Array<{window: RuntimeLimitWindow; line: UsageLine; modelGroup?: string}> = [];
  for (const [key, group] of groups) {
    const fresh = group.filter((window) => isFreshReading(window, now));
    const shown = latest(fresh.length > 0 ? fresh : group), isFresh = fresh.length > 0;
    const modelGroup = usageModelGroup(shown);
    const app = modelGroup ? "Antigravity" : appName(shown);
    const name = usageWindowName(shown, modelGroup), percent = Math.round(shown.used_percent);
    const head = t("usageSummary.head", {app, name, percent});
    const text = isFresh ? (shown.resets_at ? t("usageSummary.headResets", {head, time: formatTime(shown.resets_at, {now})}) : head) : t("usageSummary.asOf", {head, time: formatTime(shown.observed_at, {now})});
    const warn = isFresh && percent >= warnPercent;
    lines.push({window: shown, modelGroup, line: {key, text, app, window: name, windowCapital: usageWindowName(shown, modelGroup, true), observedAt: shown.observed_at, resetsAt: shown.resets_at, percent, fresh: isFresh, warn,
      noticeTitle: t("usageSummary.noticeTitle", {app, name, percent}),
      noticeDetail: shown.resets_at ? t("usageSummary.noticeDetail", {time: formatTime(shown.resets_at, {now})}) : undefined}});
  }
  lines.sort((a, b) => a.line.app.localeCompare(b.line.app) || kindOrder[a.window.kind] - kindOrder[b.window.kind]
    || (a.modelGroup ?? "").localeCompare(b.modelGroup ?? "")
    || a.window.window_minutes - b.window.window_minutes || a.line.key.localeCompare(b.line.key));
  return lines.map(({line}) => line);
}

/** A dismissal's reset time counts as the same window when a later reading is within this much of it (U-9). */
export const sameWindowMilliseconds = 60_000;

/**
 * U-9: a dismissal records the shown reading's reset time. A later reading is the same window while its reset is less than 60 s from
 * the recorded one and the recorded reset hasn't passed; a dismissal that recorded no reset holds until the group stops warning.
 * Memory of this tab only: no browser storage.
 */
export class UsageDismissals {
  private readonly seen = new Map<string, number | null>();
  dismiss(line: Pick<UsageLine, "key" | "resetsAt">): void {
    const at = line.resetsAt === null ? NaN : Date.parse(line.resetsAt);
    this.seen.set(line.key, Number.isFinite(at) ? at : null);
  }
  isDismissed(line: Pick<UsageLine, "key" | "resetsAt">, now: number): boolean {
    if (!this.seen.has(line.key)) return false;
    const recorded = this.seen.get(line.key);
    if (recorded === null || recorded === undefined) return true;
    if (recorded <= now || line.resetsAt === null) return false;
    return Math.abs(Date.parse(line.resetsAt) - recorded) < sameWindowMilliseconds;
  }
  /** A no-reset dismissal ends when its group stops warning; `warning` holds the keys of the groups that warn now. */
  settle(warning: ReadonlySet<string>): void {
    for (const [key, recorded] of this.seen) if (recorded === null && !warning.has(key)) this.seen.delete(key);
  }
}
