import {useSyncExternalStore} from "react";
import {fullTime, formatTime, type TimeOptions} from "../time-format";

/**
 * One clock for every visible time. A time is not redrawn by whatever renders it: that parent may never render again (a message row
 * and a Members row skip a render when nothing they show has changed, AT-399), yet "now" must become "1 min" and "3 min" must become
 * "14:02". The clock ticks every 15 s while any time is on the page; each time then asks for its text, and only a time whose text
 * changed renders again, so a tick renders a few `<time>` elements, never a row.
 */
const refreshMilliseconds = 15_000;
const listeners = new Set<() => void>();
let timer: ReturnType<typeof setInterval> | undefined;
function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  timer ??= setInterval(() => { for (const notify of [...listeners]) notify(); }, refreshMilliseconds);
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0 && timer !== undefined) { clearInterval(timer); timer = undefined; }
  };
}

/** A visible time in the one format, with the full date and time as its `title` and a machine-readable `dateTime`. */
export function Time({value, className, ...options}: {value: string | number | Date; className?: string} & TimeOptions) {
  const text = useSyncExternalStore(subscribe, () => formatTime(value, options), () => formatTime(value, options));
  const at = value instanceof Date ? value : new Date(value);
  const valid = !Number.isNaN(at.valueOf());
  return <time className={className} dateTime={valid ? at.toISOString() : undefined} title={fullTime(value, options)}>{text}</time>;
}
