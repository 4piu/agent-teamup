import type {Notice, ReadState} from "./types";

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

export function replyRecipientState(entry: ReadState, replyBy: string | null | undefined, now = Date.now()): string | undefined {
  if (entry.reply_state === "replied") return "Replied";
  if (replyBy && Date.parse(replyBy) <= now) return "Overdue";
  return undefined;
}

function overdueState(notice: Extract<Notice, {kind: "reply_overdue"}>): string {
  const body = notice.body;
  if (body.presence === "offline") return "They're offline";
  if (body.paused) return "They're paused";
  if (body.activity_status === "unavailable") return body.activity_reason ? `They're unavailable: ${body.activity_reason}` : "They're unavailable";
  if (body.read_state === "unread") return "They haven't read it";
  if (body.activity_status === "busy" || body.activity_status === "waiting") return "They read it and are still working";
  if (body.activity_status === "idle") return "They read it and stopped without replying";
  return "Their state is unknown";
}

export function replyNoticeText(notice: Exclude<Notice, {kind: "delivery_closed"}>, options: DeadlineFormatOptions = {}): string {
  const deadline = formatReplyDeadline(notice.body.reply_by, options);
  if (notice.kind === "reply_requested") return `${notice.body.sender_label} asked for a reply by ${deadline}.`;
  return `No reply from ${notice.body.recipient_label} by ${deadline}. ${overdueState(notice)}.`;
}
