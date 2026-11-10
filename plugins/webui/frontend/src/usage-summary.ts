import type {Member, RuntimeLimitWindow} from "./types";
import {isManaged} from "./member-row-state";
import {formatTime} from "./time-format";

/** The warning percentage used while the room's setting can't be read (USAGEWARN U-10). */
export const defaultUsageWarnPercent = 80;
export const usageFreshMilliseconds = 15 * 60_000;
/** The page re-judges freshness this often (U-8). */
export const usageRefreshMilliseconds = 60_000;

export interface UsageLine {
  /** `bucket_id` and `slot`: one window across every source (U-7). */
  key: string;
  text: string;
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
const windowName = (window: RuntimeLimitWindow): string =>
  window.kind === "five_hour" ? "5-hour" : window.kind === "weekly" ? "weekly" : `${window.window_minutes}-minute`;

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
  const lines: Array<{window: RuntimeLimitWindow; line: UsageLine}> = [];
  for (const [key, group] of groups) {
    const fresh = group.filter((window) => isFreshReading(window, now));
    const shown = latest(fresh.length > 0 ? fresh : group), isFresh = fresh.length > 0;
    const app = appName(shown), name = windowName(shown), percent = Math.round(shown.used_percent);
    const head = `${app} · ${name} ${percent}%`;
    const text = isFresh ? `${head}${shown.resets_at ? `, resets ${formatTime(shown.resets_at, {now})}` : ""}` : `${head} as of ${formatTime(shown.observed_at, {now})}`;
    const warn = isFresh && shown.used_percent >= warnPercent;
    lines.push({window: shown, line: {key, text, resetsAt: shown.resets_at, percent, fresh: isFresh, warn,
      noticeTitle: `${app}'s ${name} limit is ${percent}% used.`,
      noticeDetail: shown.resets_at ? `It resets at ${formatTime(shown.resets_at, {now})}.` : undefined}});
  }
  lines.sort((a, b) => appName(a.window).localeCompare(appName(b.window)) || kindOrder[a.window.kind] - kindOrder[b.window.kind]
    || a.window.window_minutes - b.window.window_minutes || a.line.key.localeCompare(b.line.key));
  return lines.map(({line}) => line);
}

/**
 * U-9: a dismissed notice stays away until its group's `resets_at` changes. Memory of this tab only: no browser storage.
 */
export class UsageDismissals {
  private readonly seen = new Map<string, string | null>();
  dismiss(line: Pick<UsageLine, "key" | "resetsAt">): void { this.seen.set(line.key, line.resetsAt); }
  isDismissed(line: Pick<UsageLine, "key" | "resetsAt">): boolean { return this.seen.has(line.key) && this.seen.get(line.key) === line.resetsAt; }
}
