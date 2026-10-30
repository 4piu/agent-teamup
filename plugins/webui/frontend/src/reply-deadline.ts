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

/** Overdue is room-owned; a browser clock never changes a receipt. */
export function replyRecipientState(entry: ReadState, recipientKind?: Member["kind"], senderID?: string): string | undefined {
  if (entry.member_id === senderID) return undefined;
  if (entry.reply_state === "replied") return "Replied";
  if (recipientKind === "agent" && (entry.reply_state === "reminded" || entry.reply_state === "notified")) return "Overdue";
  return undefined;
}
