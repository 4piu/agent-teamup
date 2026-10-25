import type {Member, ReadState} from "./types";

export interface DeadlineFormatOptions {now?: string | number | Date; timeZone?: string}

const dateKey = (value: Date, timeZone?: string) => new Intl.DateTimeFormat("en-CA", {
  year: "numeric", month: "2-digit", day: "2-digit", timeZone,
}).format(value);

/** The frozen reply-deadline strings use a 24-hour local time and English short month. */
export function formatReplyDeadline(value: string, options: DeadlineFormatOptions = {}): string {
  const deadline = new Date(value);
  const now = new Date(options.now ?? Date.now());
  const time = new Intl.DateTimeFormat("en-GB", {hour: "2-digit", minute: "2-digit", hourCycle: "h23", timeZone: options.timeZone}).format(deadline);
  if (dateKey(deadline, options.timeZone) === dateKey(now, options.timeZone)) return time;
  const date = new Intl.DateTimeFormat("en-US", {month: "short", day: "numeric", timeZone: options.timeZone}).format(deadline);
  return `${date}, ${time}`;
}

export function replyRecipientState(entry: ReadState, replyBy: string | null | undefined, now = Date.now(), recipientKind?: Member["kind"], senderID?: string): string | undefined {
  if (recipientKind !== "agent" || entry.member_id === senderID) return undefined;
  if (entry.reply_state === "replied") return "Replied";
  if (replyBy && Date.parse(replyBy) <= now) return "Overdue";
  return undefined;
}

/** Schedules the one presentation boundary; long platform-limited waits are continued without polling. */
export function scheduleReplyDeadline(replyBy: string | null | undefined, refresh: () => void): () => void {
  const due = replyBy ? Date.parse(replyBy) : Number.NaN;
  if (!Number.isFinite(due) || due <= Date.now()) return () => undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const schedule = () => {
    const remaining = due - Date.now();
    if (remaining <= 0) { refresh(); return; }
    timer = setTimeout(schedule, Math.min(remaining, 2_147_483_647));
  };
  schedule();
  return () => { if (timer !== undefined) clearTimeout(timer); };
}
