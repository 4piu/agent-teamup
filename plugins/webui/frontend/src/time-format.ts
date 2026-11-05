// The one time format (contract UI-1 §4). With d = now − t: a time more than 45 s in the future (clock skew) is shown absolute,
// never "in N min"; within 45 s it is "now"; up to an hour "N min"; then the local time on the same local day, "Mon 14:02" within
// the previous 6 local days, "Oct 12" in the same local year, and "Oct 12, 2025" before that. Local days are midnights in the
// viewer's time zone. `now`, the zone and the locale are injected so tests can pin them.

export interface TimeOptions { now?: number | Date; timeZone?: string; locale?: string | string[] }

const SECOND = 1000, MINUTE = 60 * SECOND, DAY_MS = 86_400_000;

const toMillis = (value: string | number | Date): number => value instanceof Date ? value.valueOf() : typeof value === "number" ? value : Date.parse(value);

/** The calendar day of an instant in a time zone, as a whole number of days (DST-safe: it counts dates, not hours). */
function localDay(at: number, timeZone: string | undefined): {day: number; year: number} {
  const parts = new Intl.DateTimeFormat("en-US", {timeZone, year: "numeric", month: "numeric", day: "numeric"}).formatToParts(at);
  const part = (type: string) => Number(parts.find((item) => item.type === type)!.value);
  return {day: Math.round(Date.UTC(part("year"), part("month") - 1, part("day")) / DAY_MS), year: part("year")};
}

/** When a waiting worker resumes (AUTORESUME): the clock time on the same local day, otherwise the weekday and the clock time; in the viewer's locale. */
export function formatResumeTime(value: string | number | Date, options: TimeOptions = {}): string {
  const at = toMillis(value);
  if (!Number.isFinite(at)) return String(value);
  const {timeZone, locale} = options;
  const now = toMillis(options.now ?? Date.now());
  const clock = new Intl.DateTimeFormat(locale, {timeZone, timeStyle: "short"}).format(at);
  if (localDay(at, timeZone).day === localDay(now, timeZone).day) return clock;
  return `${new Intl.DateTimeFormat(locale, {timeZone, weekday: "short"}).format(at)} ${clock}`;
}

/** The visible text of a time. An unparseable value is returned as it was given. */
export function formatTime(value: string | number | Date, options: TimeOptions = {}): string {
  const at = toMillis(value);
  if (!Number.isFinite(at)) return String(value);
  const now = toMillis(options.now ?? Date.now());
  const {timeZone, locale} = options;
  const age = now - at;
  if (age >= -45 * SECOND && age < 45 * SECOND) return "now";
  if (age >= 45 * SECOND && age < 60 * MINUTE) return `${Math.max(1, Math.floor(age / MINUTE))} min`;
  const then = localDay(at, timeZone), today = localDay(now, timeZone);
  const clock = () => new Intl.DateTimeFormat(locale, {timeZone, timeStyle: "short"}).format(at);
  const back = today.day - then.day;
  if (back === 0) return clock();
  if (back > 0 && back <= 6) return `${new Intl.DateTimeFormat(locale, {timeZone, weekday: "short"}).format(at)} ${clock()}`;
  if (then.year === today.year) return new Intl.DateTimeFormat(locale, {timeZone, month: "short", day: "numeric"}).format(at);
  return new Intl.DateTimeFormat(locale, {timeZone, month: "short", day: "numeric", year: "numeric"}).format(at);
}

/** The full localised date and time, for the `title` of every visible time. */
export function fullTime(value: string | number | Date, options: TimeOptions = {}): string {
  const at = toMillis(value);
  if (!Number.isFinite(at)) return String(value);
  return new Intl.DateTimeFormat(options.locale, {timeZone: options.timeZone, dateStyle: "full", timeStyle: "short"}).format(at);
}

/** The heading of a day in a conversation ("Tuesday, 20 October 2026"). It names a day, not a moment, so it is not a time. */
export function formatDay(value: string | number | Date, options: Pick<TimeOptions, "timeZone" | "locale"> = {}): string {
  const at = toMillis(value);
  if (!Number.isFinite(at)) return "Unknown day";
  return new Intl.DateTimeFormat(options.locale, {timeZone: options.timeZone, dateStyle: "full"}).format(at);
}
