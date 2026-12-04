import {useEffect, useId, useMemo, useRef, useState, useSyncExternalStore} from "react";
import {Button, Popover, useHoverNone} from "./ui";
import {Icon} from "./icons";
import {limitHue} from "./member-card-state";
import {fullTime, formatTime} from "./time-format";
import type {Member} from "./types";
import type {Notice} from "./ui";
import type {ConfigSettingsStore} from "./config-settings";
import {UsageDismissals, usageLines, usageRefreshMilliseconds, usageWarnPercent, usageWarningOn, type UsageLine} from "./usage-summary";
import {Presence} from "./presence";
import {i18n, t, useT} from "./i18n";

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
    const timer = setInterval(() => setTick((value) => value + 1), usageRefreshMilliseconds);
    return () => clearInterval(timer);
  }, [config]);
  // B-11: with the warning switched off no line warns: no notice and no warning tone, while the meter still shows usage.
  const warn = usageWarningOn(view.document?.entries) ? usageWarnPercent(view.document?.entries) : Number.POSITIVE_INFINITY;
  useT(); // re-render on a language switch
  const language = i18n.language;
  const lines = useMemo(() => usageLines(members, now(), warn), [members, warn, tick, language]);
  const at = now();
  dismissals.current.settle(new Set(lines.filter((line) => line.warn).map((line) => line.key)));
  const notices: Notice[] = lines.filter((line) => line.warn && !dismissals.current.isDismissed(line, at)).map((line) => ({
    key: `usage:${line.key}`, tone: "warning", title: line.noticeTitle, detail: line.noticeDetail, dismissLabel: t("usage.dismissWarning"),
    onDismiss: () => { dismissals.current.dismiss(line); setTick((value) => value + 1); }}));
  return {lines, notices};
}

/** The Members heading's usage gauge; the summary and warning notices share the same lines. */
export function UsageMeter({lines}: {lines: UsageLine[]}) {
  const t = useT();
  const touch = useHoverNone();
  const [anchor, setAnchor] = useState<HTMLButtonElement | null>(null);
  const [open, setOpen] = useState(false), [pinned, setPinned] = useState(false);
  const title = useRef<HTMLHeadingElement>(null), titleID = useId();
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const clear = () => { if (timer.current !== undefined) clearTimeout(timer.current); timer.current = undefined; };
  const close = () => {clear(); setOpen(false); setPinned(false);};
  const enter = () => {clear(); if (!touch) setOpen(true);};
  const leave = () => {clear(); if (!touch && !pinned) timer.current = setTimeout(() => setOpen(false), 200);};
  useEffect(() => () => clear(), []);
  useEffect(() => {
    if (open && pinned) title.current?.focus({preventScroll: true});
  }, [open, pinned]);
  useEffect(() => {
    if (!open) return;
    const escape = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      event.preventDefault(); event.stopPropagation(); close(); anchor?.focus({preventScroll: true});
    };
    window.addEventListener("keydown", escape, true);
    return () => window.removeEventListener("keydown", escape, true);
  }, [open, anchor]);
  if (!lines.length) return null;
  const fresh = lines.filter(line => line.fresh);
  const highest = Math.max(...(fresh.length ? fresh : lines).map(line => line.percent));
  const warn = lines.some(line => line.warn);
  return <>
    <Button ref={setAnchor} variant="ghost" size="icon" className="usage-gauge" aria-label={t("usage.highest", {percent: highest})} aria-haspopup="dialog" aria-expanded={open} data-warn={warn || undefined} data-historical={!fresh.length || undefined}
      onPointerEnter={enter} onPointerLeave={leave} onClick={() => {clear(); if (pinned) close(); else {setPinned(true); setOpen(true);}}}>
      <Icon name="gauge" percent={highest}/>
    </Button>
    <Presence reuse>{open && <Popover anchor={anchor} open label={t("usage.title")} side="bottom" align="end" className="usage-popover" onPointerEnter={enter} onPointerLeave={leave} initialFocus={pinned ? title : false} finalFocus={false} onOpenChange={(next, details) => {
      // The external gauge owns its toggle. A touch compatibility mousedown
      // must not dismiss it before the gauge's click can read the pinned state.
      if (details?.reason === "outside-press" && details.event.target instanceof Node && anchor?.contains(details.event.target)) {
        details.cancel(); return;
      }
      if (!next) close();
    }}>
        <h3 ref={title} id={titleID} tabIndex={-1}>{t("usage.title")}</h3>
        <div className="ui-meter-list usage-apps">{[...groupUsage(lines)].map(([app, windows]) => {
          const historical = windows.filter(line => !line.fresh);
          const shared = historical.length > 1 && historical.every(line => line.observedAt === historical[0].observedAt) ? historical[0].observedAt : undefined;
          return <section className="usage-app" key={app} aria-label={app}>
            <h4>{app}</h4>
            <ul aria-label={app}>{windows.map(line => <li className="ui-meter-row" key={line.key} data-warn={line.warn || undefined} data-historical={!line.fresh || undefined}>
              <span>{line.windowCapital}</span>
              <span role="meter" className="limit-track" aria-label={t("usage.limit", {app: line.app, window: line.window})} aria-valuemin={0} aria-valuemax={100} aria-valuenow={line.percent}>
                <span className="limit-fill" data-gradient style={{width: `${Math.min(100, Math.max(0, line.percent))}%`, "--limit-hue": limitHue(line.percent)} as React.CSSProperties}/>
              </span>
              <span title={fullTime(line.fresh ? line.resetsAt ?? line.observedAt : line.observedAt)}>{line.percent}%{line.fresh ? line.resetsAt ? ` · ${formatTime(line.resetsAt)}` : "" : <span className={shared ? "visually-hidden" : undefined}>{" "}{t("usage.asOf", {time: formatTime(line.observedAt)})}</span>}</span>
            </li>)}</ul>
            {shared && <p className="usage-freshness" title={fullTime(shared)} aria-hidden="true">{t("usage.asOf", {time: formatTime(shared)})}</p>}
          </section>;
        })}</div>
    </Popover>}</Presence>
  </>;
}

function groupUsage(lines: UsageLine[]): Map<string, UsageLine[]> {
  const groups = new Map<string, UsageLine[]>();
  for (const line of lines) {
    const group = groups.get(line.app);
    if (group) group.push(line);
    else groups.set(line.app, [line]);
  }
  return groups;
}
