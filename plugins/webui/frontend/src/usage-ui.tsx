import {useEffect, useMemo, useRef, useState, useSyncExternalStore} from "react";
import type {Member} from "./types";
import type {Notice} from "./ui";
import type {ConfigSettingsStore} from "./config-settings";
import {UsageDismissals, usageLines, usageRefreshMilliseconds, usageWarnPercent, type UsageLine} from "./usage-summary";
import "./usage.css";

export interface UsageSummary {
  lines: UsageLine[];
  /** The warning notices for the main notice stack (U-9). */
  notices: Notice[];
}

/**
 * The room's usage summary: one line per usage window, and a warning notice for each window that is nearly used. Freshness is
 * judged again every 60 s and whenever the members change (U-8); the setting comes from the configuration store (U-10).
 */
export function useUsageSummary(members: ReadonlyArray<Member>, config: ConfigSettingsStore, now: () => number = Date.now): UsageSummary {
  const view = useSyncExternalStore(config.subscribe, config.current, config.current);
  const [tick, setTick] = useState(0);
  const dismissals = useRef(new UsageDismissals());
  useEffect(() => {
    void config.load();
    const timer = setInterval(() => setTick((value) => value + 1), usageRefreshMilliseconds);
    return () => clearInterval(timer);
  }, [config]);
  const warn = usageWarnPercent(view.document?.entries);
  const lines = useMemo(() => usageLines(members, now(), warn), [members, warn, tick]);
  const at = now();
  dismissals.current.settle(new Set(lines.filter((line) => line.warn).map((line) => line.key)));
  const notices: Notice[] = lines.filter((line) => line.warn && !dismissals.current.isDismissed(line, at)).map((line) => ({
    key: `usage:${line.key}`, tone: "warning", title: line.noticeTitle, detail: line.noticeDetail, dismissLabel: "Dismiss usage warning",
    onDismiss: () => { dismissals.current.dismiss(line); setTick((value) => value + 1); }}));
  return {lines, notices};
}

/** The Usage block at the top of the roster panel: absent when no window exists. */
export function UsageBlock({lines}: {lines: UsageLine[]}) {
  if (lines.length === 0) return null;
  return <section className="usage-block" aria-labelledby="usage-heading">
    <h3 id="usage-heading">Usage</h3>
    <ul>{lines.map((line) => <li key={line.key} data-warn={line.warn || undefined} data-historical={line.fresh ? undefined : "true"}>{line.text}</li>)}</ul>
  </section>;
}
